"""Tests for the video editor backend (no real ffmpeg/ffprobe processes).

Written with ``unittest.TestCase`` and ``TemporaryDirectory`` so the suite runs
under both ``python -m unittest discover`` and pytest.
"""
import io
import json
import subprocess
import tempfile
import threading
import time
import unittest
from dataclasses import fields
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import patch

from tests._path import *  # noqa: F401,F403

# pytest prepends the project root, which also contains a gui.py launcher.
# Pin the package so collection order cannot change what `gui` resolves to.
import gui  # noqa: F401,E402

from gui.webapp import video_editor as ve


def _probe_payload(duration="6.0"):
    """Realistic ffprobe JSON used by the fake subprocess.run."""
    return json.dumps(
        {
            "streams": [
                {
                    "codec_name": "h264",
                    "codec_type": "video",
                    "width": 640,
                    "height": 360,
                    "r_frame_rate": "30/1",
                    "avg_frame_rate": "30000/1001",
                    "duration": duration,
                },
                {"codec_name": "aac", "codec_type": "audio"},
            ],
            "format": {"duration": duration},
        }
    ).encode("utf-8")


def _fake_run(cmd, **kwargs):
    """Answer ffprobe queries and thumbnail runs without touching the disk."""
    if "-show_entries" in cmd:
        return subprocess.CompletedProcess(cmd, 0, stdout=_probe_payload(), stderr=b"")
    return subprocess.CompletedProcess(cmd, 0, stdout=b"", stderr=b"")


class _RecordingRun:
    """Calls through to ``_fake_run`` while remembering every invocation."""

    def __init__(self, run=None):
        self.run = run or _fake_run
        self.calls = []

    def __call__(self, cmd, **kwargs):
        self.calls.append((cmd, kwargs))
        return self.run(cmd, **kwargs)


class _FakePopen:
    """Minimal Popen stand-in with iterable stdout and a readable stderr."""

    def __init__(self, cmd, lines="", returncode=0, on_wait=None):
        self.cmd = cmd
        self.stdout = io.StringIO(lines)
        self.stderr = io.StringIO("internal-secret-stderr\n")
        self.returncode = returncode
        self.on_wait = on_wait
        self.wait_timeout = None
        self.killed = False

    def wait(self, timeout=None):
        self.wait_timeout = timeout
        if self.on_wait is not None:
            return self.on_wait(self)
        return self.returncode

    def poll(self):
        return self.returncode

    def kill(self):
        self.killed = True
        self.returncode = -9


class _PopenFactory:
    """Build fake ffmpeg processes and record how they were launched."""

    def __init__(self, lines="", returncode=0, writer=None, on_wait=None):
        self.lines = lines
        self.returncode = returncode
        self.writer = writer
        self.on_wait = on_wait
        self.calls = []
        self.procs = []

    def __call__(self, cmd, **kwargs):
        self.calls.append((cmd, kwargs))
        proc = _FakePopen(cmd, self.lines, self.returncode, self.on_wait)
        if self.writer is not None:
            self.writer(cmd, proc)
        self.procs.append(proc)
        return proc


def _namespace(popen, run=None):
    """A drop-in replacement for the module-level ``subprocess`` reference."""
    return SimpleNamespace(
        Popen=popen,
        run=run or _fake_run,
        PIPE=subprocess.PIPE,
        DEVNULL=subprocess.DEVNULL,
        TimeoutExpired=subprocess.TimeoutExpired,
    )


class VideoEditorTests(unittest.TestCase):
    def setUp(self):
        self._tmp = tempfile.TemporaryDirectory()
        self.folder = Path(self._tmp.name)
        self.source = self.folder / "source.mp4"
        self.source.write_bytes(b"source-data")
        self.output = self.folder / "clip.mp4"

    def tearDown(self):
        self._tmp.cleanup()

    def _write_output(self, cmd, _proc=None, size=2048):
        """Simulate ffmpeg creating the output file before wait() returns."""
        target = Path(cmd[-1])
        target.parent.mkdir(parents=True, exist_ok=True)
        target.write_bytes(b"x" * size)

    @staticmethod
    def _wait_for(predicate, timeout=2.0):
        """Bounded polling for asynchronous job state (no long sleeps)."""
        deadline = time.monotonic() + timeout
        while not predicate():
            if time.monotonic() >= deadline:
                return False
            time.sleep(0.005)
        return True

    # ------------------------------------------------------------- validation
    def test_validation_errors_are_synchronous_and_safe(self):
        existing = self.folder / "exists.mp4"
        existing.write_bytes(b"old")
        cases = [
            (
                dict(source=self.folder / "missing.mp4", output_path=self.output,
                     start=0, end=1, mode="precise"),
                "does not exist",
            ),
            (
                dict(source=self.folder, output_path=self.output,
                     start=0, end=1, mode="precise"),
                "does not exist",
            ),
            (
                dict(source=self.source, output_path=self.output,
                     start=2, end=1, mode="precise"),
                "greater than start",
            ),
            (
                dict(source=self.source, output_path=self.output,
                     start=1, end=1, mode="precise"),
                "greater than start",
            ),
            (
                dict(source=self.source, output_path=self.output,
                     start=-1, end=2, mode="precise"),
                "zero or greater",
            ),
            (
                dict(source=self.source, output_path=self.output,
                     start=float("nan"), end=2, mode="precise"),
                "finite number",
            ),
            (
                dict(source=self.source, output_path=self.output,
                     start=0, end=float("inf"), mode="precise"),
                "finite number",
            ),
            (
                dict(source=self.source, output_path=self.output,
                     start=0, end=1, mode="ultra"),
                "must be 'fast' or 'precise'",
            ),
            (
                dict(source=self.source, output_path=self.folder / "clip.mkv",
                     start=0, end=1, mode="precise"),
                ".mp4",
            ),
            (
                dict(source=self.source, output_path=existing,
                     start=0, end=1, mode="precise"),
                "already exists",
            ),
        ]
        factory = _PopenFactory()
        with patch.object(ve, "subprocess", _namespace(factory)):
            for kwargs, expected in cases:
                with self.subTest(kwargs=kwargs):
                    with self.assertRaises(ve.TrimError) as ctx:
                        ve.trim_clip(**kwargs)
                    self.assertIn(expected, str(ctx.exception))
        self.assertEqual(factory.calls, [])

    # ------------------------------------------------------------ probing
    def test_probe_video_parses_streams_and_custom_ffprobe_path(self):
        run = _RecordingRun()
        custom_ffmpeg = str(self.folder / "ffmpeg.exe")
        with patch.object(ve, "subprocess", _namespace(_PopenFactory(), run)):
            info = ve.probe_video(self.source, custom_ffmpeg)

        self.assertEqual(
            info,
            {
                "duration": 6.0,
                "fps": 29.97,
                "width": 640,
                "height": 360,
                "has_audio": True,
                "codec": "h264",
            },
        )
        cmd = run.calls[0][0]
        self.assertEqual(cmd[0], str(self.folder / "ffprobe.exe"))
        self.assertIn(str(self.source), cmd)
        self.assertIn("-of", cmd)
        self.assertIn("json", cmd)

    def test_probe_video_returns_defaults_when_ffprobe_fails(self):
        def broken(_cmd, **_kwargs):
            raise OSError("ffprobe is unavailable")

        with patch.object(ve, "subprocess", _namespace(_PopenFactory(), broken)):
            info = ve.probe_video(self.folder / "missing.mp4")
        self.assertEqual(
            info,
            {
                "duration": 0.0,
                "fps": 0.0,
                "width": 0,
                "height": 0,
                "has_audio": False,
                "codec": "",
            },
        )

    def test_ffprobe_path_derivation_and_fallback(self):
        self.assertEqual(
            ve._ffprobe_path(str(self.folder / "ffmpeg.exe")),
            str(self.folder / "ffprobe.exe"),
        )
        self.assertEqual(ve._ffprobe_path("ffmpeg"), "ffprobe")
        self.assertEqual(ve._ffprobe_path(""), "ffprobe")

    # ------------------------------------------------------- precise trimming
    def test_precise_trim_builds_accurate_reencode_command(self):
        factory = _PopenFactory(writer=self._write_output)
        run = _RecordingRun()
        with patch.object(ve, "subprocess", _namespace(factory, run)), \
             patch.object(ve, "resolve_encoder", return_value="libx264") as resolve:
            result = ve.trim_clip(
                self.source, self.output, 1.5, 3.5,
                ffmpeg_path="C:/bin/ffmpeg.exe", encoder="auto", mode="precise",
            )

        resolve.assert_called_once_with("auto", "C:/bin/ffmpeg.exe")
        cmd, kwargs = factory.calls[0]
        self.assertEqual(cmd[0], "C:/bin/ffmpeg.exe")
        self.assertEqual(cmd[cmd.index("-ss") + 1], "1.5")
        self.assertEqual(cmd[cmd.index("-t") + 1], "2.0")
        self.assertEqual(cmd[cmd.index("-i") + 1], str(self.source))
        self.assertEqual(cmd[cmd.index("-c:v") + 1], "libx264")
        self.assertEqual(cmd[cmd.index("-crf") + 1], "20")
        self.assertEqual(cmd[cmd.index("-c:a") + 1], "aac")
        self.assertEqual(cmd[cmd.index("-b:a") + 1], "192k")
        self.assertEqual(cmd[cmd.index("-movflags") + 1], "+faststart")
        self.assertEqual(cmd[cmd.index("-progress") + 1], "pipe:1")
        self.assertIn("-nostats", cmd)
        self.assertIn("-y", cmd)
        self.assertNotIn("copy", cmd)
        self.assertEqual(cmd[-1], str(self.output))
        self.assertEqual(kwargs["stdout"], subprocess.PIPE)
        self.assertEqual(kwargs["stderr"], subprocess.PIPE)
        self.assertTrue(kwargs["text"])
        self.assertGreater(factory.procs[0].wait_timeout, 0)

        self.assertEqual(
            result,
            {"path": str(self.output), "duration": 6.0, "size": 2048},
        )
        self.assertTrue(self.output.is_file())
        self.assertTrue(self.output.with_suffix(".json").is_file())
        thumb_calls = [c for c, _ in run.calls if "-frames:v" in c]
        self.assertEqual(len(thumb_calls), 1)
        thumb_cmd = thumb_calls[0]
        self.assertEqual(thumb_cmd[thumb_cmd.index("-vf") + 1], "scale=320:-2")
        self.assertEqual(thumb_cmd[-1], str(self.output.with_suffix(".jpg")))
        self.assertLessEqual(float(thumb_cmd[thumb_cmd.index("-ss") + 1]), 2.0)

    # ---------------------------------------------------------- fast trimming
    def test_fast_trim_is_stream_copy_without_encoder_resolution(self):
        factory = _PopenFactory(writer=self._write_output)

        def no_resolve(*_args, **_kwargs):
            raise AssertionError("stream copy must not resolve an encoder")

        with patch.object(ve, "subprocess", _namespace(factory)), \
             patch.object(ve, "resolve_encoder", side_effect=no_resolve):
            result = ve.trim_clip(self.source, self.output, 0.0, 4.0, mode="fast")

        cmd = factory.calls[0][0]
        self.assertEqual(cmd[cmd.index("-c") + 1], "copy")
        self.assertEqual(cmd[cmd.index("-avoid_negative_ts") + 1], "make_zero")
        self.assertEqual(cmd[cmd.index("-movflags") + 1], "+faststart")
        self.assertEqual(cmd[cmd.index("-progress") + 1], "pipe:1")
        self.assertIn("-nostats", cmd)
        self.assertNotIn("-c:v", cmd)
        self.assertNotIn("-crf", cmd)
        self.assertEqual(result["path"], str(self.output))

    # -------------------------------------------------------------- progress
    def test_progress_parsing_is_monotonic_bounded_and_callback_safe(self):
        lines = (
            "frame=1\n"
            "out_time_ms=1000000\n"       # 1s of 4s -> 25%
            "out_time=00:00:02.00\n"      # 50%
            "out_time_ms=8000000\n"       # 100%
            "out_time_ms=12000000\n"      # clamped, already at 100
            "out_time=N/A\n"              # malformed -> ignored
            "out_time_ms=not-a-number\n"  # malformed -> ignored
            "unrelated=42\n"
        )
        factory = _PopenFactory(lines=lines, writer=self._write_output)
        seen = []

        def callback(value):
            seen.append(value)
            if len(seen) == 1:
                raise RuntimeError("UI listener disappeared")

        with patch.object(ve, "subprocess", _namespace(factory)):
            ve.trim_clip(self.source, self.output, 0, 4, progress_cb=callback)

        self.assertEqual(seen, [25.0, 50.0, 100.0])
        self.assertTrue(all(0 <= value <= 100 for value in seen))
        self.assertEqual(seen, sorted(seen))

    def test_progress_ignores_malformed_values(self):
        self.assertIsNone(ve._parse_progress("out_time_ms=abc", 4))
        self.assertIsNone(ve._parse_progress("out_time=1:bad:2", 4))
        self.assertIsNone(ve._parse_progress("other=1000000", 4))
        self.assertIsNone(ve._parse_progress("out_time_ms=-5", 4))
        self.assertEqual(ve._parse_progress("out_time_ms=2000000", 4), 50.0)

    # ------------------------------------------------------- success metadata
    def test_sidecar_is_valid_for_missing_corrupt_and_partial_sources(self):
        payloads = [None, "not json at all", '["a", "b"]',
                    json.dumps({"username": "alice", "duration": 999})]
        for index, payload in enumerate(payloads):
            with self.subTest(payload=payload):
                output = self.folder / f"clip-{index}.mp4"
                source_sidecar = self.source.with_suffix(".json")
                if payload is None:
                    source_sidecar.unlink(missing_ok=True)
                else:
                    source_sidecar.write_text(payload, encoding="utf-8")

                factory = _PopenFactory(writer=self._write_output)
                with patch.object(ve, "probe_video", return_value={"duration": 2.0}), \
                        patch.object(ve, "subprocess", _namespace(factory)):
                    ve.trim_clip(self.source, output, 1.0, 3.0, mode="fast")

                data = json.loads(output.with_suffix(".json").read_text(encoding="utf-8"))
                self.assertIsInstance(data, dict)
                self.assertEqual(data["duration"], 2.0)
                self.assertEqual(data["bytes"], 2048)
                self.assertEqual(data["file"], output.name)
                self.assertEqual(data["source"], str(self.source))
                self.assertEqual(data["trim_start"], 1.0)
                self.assertEqual(data["trim_end"], 3.0)
                self.assertEqual(data["trim_mode"], "fast")
                if payload and payload.startswith("{"):
                    self.assertEqual(data["username"], "alice")
        self.source.with_suffix(".json").unlink(missing_ok=True)

    def test_output_parent_directories_are_created(self):
        output = self.folder / "nested" / "deeper" / "clip.mp4"
        factory = _PopenFactory(writer=self._write_output)
        with patch.object(ve, "subprocess", _namespace(factory)):
            result = ve.trim_clip(self.source, output, 0.0, 1.0, mode="fast")
        self.assertTrue(output.is_file())
        self.assertEqual(result["path"], str(output))
        self.assertTrue(output.with_suffix(".json").is_file())

    def test_thumbnail_failure_does_not_fail_the_trim(self):
        def run_without_thumb(cmd, **kwargs):
            if "-frames:v" in cmd:
                raise OSError("thumbnail encoder unavailable")
            return _fake_run(cmd, **kwargs)

        factory = _PopenFactory(writer=self._write_output)
        with patch.object(ve, "subprocess", _namespace(factory, run_without_thumb)):
            result = ve.trim_clip(self.source, self.output, 0, 2, mode="fast")

        self.assertTrue(self.output.is_file())
        self.assertTrue(self.output.with_suffix(".json").is_file())
        self.assertFalse(self.output.with_suffix(".jpg").exists())
        self.assertEqual(result["size"], 2048)

    # --------------------------------------------------------------- failures
    def test_ffmpeg_failure_cleans_partial_files_and_hides_stderr(self):
        def write_partials(cmd, _proc):
            target = Path(cmd[-1])
            target.write_bytes(b"partial")
            target.with_suffix(".json").write_text("{}", encoding="utf-8")
            target.with_suffix(".jpg").write_bytes(b"partial")

        factory = _PopenFactory(returncode=2, writer=write_partials)
        with patch.object(ve, "subprocess", _namespace(factory)):
            with self.assertRaises(ve.TrimError) as ctx:
                ve.trim_clip(self.source, self.output, 0, 2, mode="fast")

        message = str(ctx.exception)
        self.assertIn("exit code 2", message)
        self.assertNotIn("internal-secret-stderr", message)
        for path in (self.output, self.output.with_suffix(".json"),
                     self.output.with_suffix(".jpg")):
            self.assertFalse(path.exists())
        self.assertTrue(self.source.is_file())

    def test_empty_output_is_an_error_and_is_cleaned(self):
        factory = _PopenFactory()  # ffmpeg "succeeds" but writes nothing
        with patch.object(ve, "subprocess", _namespace(factory)):
            with self.assertRaises(ve.TrimError) as ctx:
                ve.trim_clip(self.source, self.output, 0, 2, mode="fast")
        self.assertIn("empty", str(ctx.exception))
        self.assertFalse(self.output.exists())

    def test_timeout_is_reported_and_process_is_killed(self):
        def timed_out(proc):
            proc.returncode = None
            raise subprocess.TimeoutExpired("ffmpeg", ve.TRIM_TIMEOUT)

        factory = _PopenFactory(writer=self._write_output, on_wait=timed_out)
        with patch.object(ve, "subprocess", _namespace(factory)):
            with self.assertRaises(ve.TrimError) as ctx:
                ve.trim_clip(self.source, self.output, 0, 2, mode="fast")
        self.assertIn("Timed out", str(ctx.exception))
        self.assertTrue(factory.procs[0].killed)
        self.assertFalse(self.output.exists())

    def test_blocking_stdout_cannot_bypass_the_deadline(self):
        """A stalled ffmpeg that emits no lines must still hit the timeout.

        The old ``for line in proc.stdout`` only checked the clock *after* a
        line arrived, so a silent hang could block a worker forever.
        """
        class BlockingStdout:
            def __init__(self):
                self.release = threading.Event()

            def __iter__(self):
                return self

            def __next__(self):
                self.release.wait(2)  # never yields a progress line
                raise StopIteration

            def close(self):
                pass

        blocker = BlockingStdout()
        created = []

        def popen(cmd, **_kwargs):
            proc = _FakePopen(cmd)
            proc.returncode = None  # still running when the deadline fires
            proc.stdout = blocker
            created.append(proc)
            return proc

        fake = SimpleNamespace(
            Popen=popen,
            run=_fake_run,
            PIPE=subprocess.PIPE,
            DEVNULL=subprocess.DEVNULL,
            TimeoutExpired=subprocess.TimeoutExpired,
        )
        started = time.monotonic()
        try:
            with patch.object(ve, "TRIM_TIMEOUT", 0.05), \
                 patch.object(ve, "subprocess", fake):
                with self.assertRaises(ve.TrimError) as ctx:
                    ve.trim_clip(self.source, self.output, 0, 2, mode="fast")
        finally:
            blocker.release.set()

        self.assertIn("Timed out", str(ctx.exception))
        self.assertLess(time.monotonic() - started, 1.5)
        self.assertTrue(created[0].killed)
        self.assertFalse(self.output.exists())

    # ---------------------------------------------------------- job manager
    def test_manager_success_state_progress_and_completion_hook(self):
        manager = ve.TrimJobManager()
        observed = {}

        def fake_trim(src, output_path, start, end, **kwargs):
            observed["thread"] = threading.current_thread().name
            kwargs["progress_cb"](40.0)
            kwargs["progress_cb"](10.0)  # stale updates must be ignored
            return {"path": str(output_path), "duration": 2.0, "size": 4}

        events = []
        with patch.object(ve, "trim_clip", side_effect=fake_trim):
            job = manager.start(
                self.source, self.output, 1.0, 3.0,
                output_name="clip.mp4",
                on_complete=lambda finished: events.append(
                    (finished.id, finished.status)
                ),
            )

        self.assertIn(job.status, ("queued", "running", "done"))
        self.assertTrue(self._wait_for(lambda: job.status == "done"))
        self.assertEqual(observed["thread"], f"trim-{job.id}")
        self.assertEqual(job.progress, 100.0)
        self.assertEqual(job.duration, 2.0)
        self.assertEqual(job.message, "Clip ready")
        self.assertIsNone(job.error)
        self.assertIsNotNone(job.finished_at)
        self.assertIs(manager.get(job.id), job)
        self.assertIsNone(manager.get("does-not-exist"))
        self.assertIn(job, manager.list())
        self.assertEqual(events, [(job.id, "done")])

    def test_manager_error_state_and_broken_completion_hook(self):
        manager = ve.TrimJobManager()

        def bad_callback(_job):
            raise RuntimeError("SSE broadcast exploded")

        with patch.object(ve, "trim_clip", side_effect=ve.TrimError("bad clip")):
            job = manager.start(
                self.source, self.output, 0, 1, output_name="clip.mp4",
                on_complete=bad_callback,
            )
        self.assertTrue(self._wait_for(lambda: job.status == "error"))
        self.assertEqual(job.error, "bad clip")
        self.assertEqual(job.message, "Trim failed")
        self.assertIsNotNone(job.finished_at)

    def test_manager_validates_before_spawning_a_thread(self):
        manager = ve.TrimJobManager()
        with patch.object(ve, "trim_clip", side_effect=AssertionError("must not run")):
            with self.assertRaises(ve.TrimError):
                manager.start(
                    self.source, self.folder / "clip.mp4", 5, 1,
                    output_name="clip.mp4",
                )
        self.assertEqual(manager.list(), [])

    def test_manager_retains_only_the_last_fifty_jobs(self):
        manager = ve.TrimJobManager()
        result = {"path": "unused", "duration": 1.0, "size": 1}
        jobs = []
        with patch.object(ve, "trim_clip", return_value=result):
            for index in range(55):
                jobs.append(
                    manager.start(
                        self.source, self.folder / f"clip-{index}.mp4",
                        0, 1, output_name=f"clip-{index}.mp4",
                    )
                )
        retained = manager.list()
        self.assertEqual(len(retained), 50)
        self.assertIsNone(manager.get(jobs[0].id))
        self.assertIs(manager.get(jobs[-1].id), jobs[-1])
        self.assertEqual(retained[0].id, jobs[-1].id)

    def test_manager_caps_concurrent_workers(self):
        manager = ve.TrimJobManager()
        gate = threading.Event()
        monitor = threading.Condition()
        state = {"active": 0, "peak": 0}

        def slow_trim(_src, output_path, _start, _end, **_kwargs):
            with monitor:
                state["active"] += 1
                state["peak"] = max(state["peak"], state["active"])
                monitor.notify_all()
            gate.wait(3)
            with monitor:
                state["active"] -= 1
            return {"path": str(output_path), "duration": 1.0, "size": 4}

        result = {"path": "unused", "duration": 1.0, "size": 1}
        try:
            with patch.object(ve, "trim_clip", side_effect=slow_trim):
                jobs = [
                    manager.start(
                        self.source, self.folder / f"cap-{index}.mp4", 0, 1,
                        output_name=f"cap-{index}.mp4",
                    )
                    for index in range(7)
                ]
                self.assertTrue(
                    self._wait_for(lambda: state["peak"] == ve.MAX_TRIM_WORKERS)
                )
                # Give the queued workers a chance to (incorrectly) start.
                time.sleep(0.05)
                running = [job for job in jobs if job.status == "running"]
                queued = [job for job in jobs if job.status == "queued"]
                self.assertEqual(len(running), ve.MAX_TRIM_WORKERS)
                self.assertEqual(len(queued), len(jobs) - ve.MAX_TRIM_WORKERS)
                gate.set()  # release while the fake trim_clip is still installed
                self.assertTrue(
                    self._wait_for(
                        lambda: all(job.status == "done" for job in jobs)
                    )
                )
        finally:
            gate.set()

        self.assertEqual(state["peak"], ve.MAX_TRIM_WORKERS)
        self.assertEqual(state["active"], 0)

    def test_manager_never_evicts_queued_or_running_jobs(self):
        with patch.object(ve, "MAX_TRIM_WORKERS", 80):
            manager = ve.TrimJobManager()
            gate = threading.Event()

            def slow_trim(_src, output_path, _start, _end, **_kwargs):
                gate.wait(3)
                return {"path": str(output_path), "duration": 1.0, "size": 4}

            try:
                with patch.object(ve, "trim_clip", side_effect=slow_trim):
                    blocked = [
                        manager.start(
                            self.source, self.folder / f"slow-{index}.mp4", 0, 1,
                            output_name=f"slow-{index}.mp4",
                        )
                        for index in range(55)
                    ]
                    self.assertTrue(
                        self._wait_for(
                            lambda: all(j.status == "running" for j in blocked)
                        )
                    )

                    def fast_trim(_src, output_path, _start, _end, **_kwargs):
                        return {
                            "path": str(output_path), "duration": 1.0, "size": 4,
                        }

                    with patch.object(ve, "trim_clip", side_effect=fast_trim):
                        quick = [
                            manager.start(
                                self.source, self.folder / f"quick-{index}.mp4",
                                0, 1, output_name=f"quick-{index}.mp4",
                            )
                            for index in range(8)
                        ]
                    self.assertTrue(
                        self._wait_for(lambda: all(j.status == "done" for j in quick))
                    )
                for job in blocked:
                    self.assertIs(manager.get(job.id), job)
            finally:
                gate.set()

    def test_manager_single_flight_for_the_same_output(self):
        manager = ve.TrimJobManager()
        gate = threading.Event()

        def slow_trim(_src, output_path, _start, _end, **_kwargs):
            gate.wait(3)
            return {"path": str(output_path), "duration": 1.0, "size": 4}

        try:
            with patch.object(ve, "trim_clip", side_effect=slow_trim):
                first = manager.start(
                    self.source, self.output, 0, 1, output_name="clip.mp4"
                )
                with self.assertRaises(ve.TrimError) as ctx:
                    manager.start(
                        self.source, self.output, 0, 1, output_name="clip.mp4"
                    )
                self.assertIn("already being trimmed", str(ctx.exception))
                gate.set()
                self.assertTrue(self._wait_for(lambda: first.status == "done"))
                # The claim is released on completion: a later request works.
                second = manager.start(
                    self.source, self.output, 0, 1, output_name="clip.mp4"
                )
                self.assertNotEqual(first.id, second.id)
                self.assertTrue(self._wait_for(lambda: second.status == "done"))
        finally:
            gate.set()

    def test_public_is_json_safe_and_contains_every_field(self):
        job = ve.TrimJob(
            id="abc123",
            source="C:/recordings/source.mp4",
            output_path="C:/recordings/clip.mp4",
            output_name="clip.mp4",
            start=1.5,
            end=3.5,
            mode="precise",
            status="done",
            progress=100.0,
            message="Clip ready",
            duration=2.0,
            error=None,
            created_at=1000.0,
            finished_at=1002.0,
        )
        public = job.public()
        self.assertEqual(set(public), {field.name for field in fields(ve.TrimJob)})
        encoded = json.loads(json.dumps(public))
        self.assertEqual(encoded["id"], "abc123")
        self.assertEqual(encoded["duration"], 2.0)
        self.assertIsNone(encoded["error"])
        self.assertEqual(encoded["progress"], 100.0)


if __name__ == "__main__":
    unittest.main()
