import os
import subprocess
import time
from pathlib import Path

import ffmpeg

from utils.ffmpeg import resolve_ffmpeg
from utils.no_window import kwargs as _no_window_kwargs
from utils.logger_manager import logger

# A malformed/stalled FLV must never hang the recorder thread forever; mirror
# recorder_service._convert's bounded ffmpeg run.
_FFMPEG_TIMEOUT_S = 600


def _renamed(path: str | Path, extension: str) -> str:
    """Change only the filename's capture suffix, never a directory substring.

    A plain ``str.replace("_flv.mp4", ...)`` also rewrites parent directories
    containing that text and sends ffmpeg's output to a path nobody created.
    """
    p = Path(path)
    name = p.name
    if name.endswith("_flv.mp4"):
        base = name[:-len("_flv.mp4")]
    else:
        base = p.stem
    return str(p.with_name(base + extension))


class VideoManagement:
    @staticmethod
    def _discard_partial(
        output_file: str, source: str, *, output_preexisting: bool = False
    ) -> None:
        """Remove only this run's partial output after a failed conversion."""
        if output_preexisting:
            return
        out = Path(output_file)
        try:
            if os.path.abspath(os.fspath(out)) == os.path.abspath(os.fspath(source)):
                return
            out.unlink(missing_ok=True)
        except OSError:
            pass
        # Do not recursively glob `<stem>.tmp*.mp4`: matching files can
        # predate this run. No temporary outputs are created by this helper.

    @staticmethod
    def _preserve_as_flv(source: str) -> str | None:
        """Rename raw FLV bytes to an honest `.flv` name after a failed run.

        The capture file is named ``*_flv.mp4`` while recording; leaving it
        there after a failed conversion makes recordings browsers (which glob
        ``*.mp4``) list raw FLV as a finished MP4. Uniquify instead of
        overwriting an existing ``.flv`` so footage is never deleted.
        Returns the preserved path, or None when there was nothing to rename
        (missing source, or a rename that the OS refused).
        """
        src = Path(source)
        if src.name.endswith(".flv"):
            return str(src)
        try:
            if not os.path.lexists(src):
                return None
        except OSError:
            return None
        target = Path(_renamed(str(src), ".flv"))
        candidate = target
        suffix = 0
        while os.path.lexists(candidate):
            suffix += 1
            candidate = target.with_name(f"{target.stem}_{suffix}.flv")
        try:
            os.rename(src, candidate)
        except OSError as rename_error:
            logger.error(
                f"Could not rename raw recording {src} to {candidate}: "
                f"{rename_error}; keeping the source recording as-is."
            )
            return None
        logger.info(f"Raw recording preserved as FLV: {candidate}")
        return str(candidate)

    @staticmethod
    def wait_for_file_release(file: str | Path, timeout: int = 10) -> bool:
        """
        Wait until the file is released (not locked anymore) or timeout is reached.

        Returns False for a missing path instead of creating an empty file via
        ``open(..., "ab")``, so a bad path cannot pass the lock check.
        """
        path = Path(file)
        if not path.is_file():
            return False

        start_time = time.time()
        while time.time() - start_time < timeout:
            try:
                with open(path, "rb"):
                    return True
            except PermissionError:
                time.sleep(0.5)
        return False

    @staticmethod
    def convert_flv_to_mp4(
        file: str | Path,
        bitrate: str | None = None,
        ffmpeg_path: str | None = None,
        force_reencode: bool = False,
    ) -> bool:
        """
        Convert the video from flv format to mp4 format with a bounded ffmpeg run.

        ``force_reencode`` is needed when a reconnect changed the H.264 decoder
        configuration: MP4 stores SPS/PPS once, so -c copy would keep the old
        config and every later frame would be undecodable.

        Returns True only when a usable MP4 was produced. On every failure
        path the raw source is preserved under an honest ``.flv`` name (never
        deleted, never left masquerading as ``*_flv.mp4``) and False is
        returned; existing callers that ignore the result are unaffected.
        """
        file = str(file)
        output_file = _renamed(file, ".mp4")
        output_preexisting = os.path.lexists(output_file)
        logger.info("Converting {} to MP4 format...".format(file))

        if output_preexisting:
            logger.error(
                f"Refusing to overwrite existing MP4 output at {output_file}; "
                "source recording was kept."
            )
            # The pre-existing MP4 is not ours to discard; only the raw
            # source's (dishonest) name changes.
            VideoManagement._preserve_as_flv(file)
            return False

        if not VideoManagement.wait_for_file_release(file):
            logger.error(
                f"File {file} is still locked after waiting. Skipping conversion."
            )
            VideoManagement._preserve_as_flv(file)
            return False

        try:
            output_args = {
                "c": "copy",
                "y": None,  # ffmpeg-python emits a bare -y for None
                "movflags": "+faststart",
            }
            if bitrate or force_reencode:
                del output_args["c"]
                output_args["c:v"] = "libx264"
                output_args["c:a"] = "copy"
                output_args["preset"] = "veryfast"
                if bitrate:
                    output_args["b:v"] = bitrate
                else:
                    output_args["crf"] = "23"

            # Compile the ffmpeg-python stream into an argument list, then run
            # it ourselves so we can bound the wait and check the exit status.
            cmd = [
                resolve_ffmpeg(ffmpeg_path),
                *ffmpeg.input(file).output(output_file, **output_args).get_args(),
            ]
            subprocess.run(
                cmd,
                stdout=subprocess.DEVNULL,
                stderr=subprocess.PIPE,
                check=True,
                timeout=_FFMPEG_TIMEOUT_S,
                **_no_window_kwargs(),
            )

        except subprocess.TimeoutExpired:
            VideoManagement._discard_partial(
                output_file, file, output_preexisting=output_preexisting
            )
            logger.error(
                f"ffmpeg conversion timed out after {_FFMPEG_TIMEOUT_S}s: {file}"
            )
            VideoManagement._preserve_as_flv(file)
            return False
        except subprocess.CalledProcessError as e:
            VideoManagement._discard_partial(
                output_file, file, output_preexisting=output_preexisting
            )
            stderr = (
                e.stderr.decode(errors="replace")
                if isinstance(e.stderr, bytes)
                else str(e.stderr or e)
            )
            logger.error(f"ffmpeg conversion failed: {stderr}")
            VideoManagement._preserve_as_flv(file)
            return False
        except Exception as e:
            VideoManagement._discard_partial(
                output_file, file, output_preexisting=output_preexisting
            )
            logger.error(f"ffmpeg conversion failed: {e}")
            VideoManagement._preserve_as_flv(file)
            return False

        # Never delete the source unless ffmpeg produced a non-empty output.
        output_path = Path(output_file)
        if not output_path.is_file() or output_path.stat().st_size == 0:
            VideoManagement._discard_partial(
                output_file, file, output_preexisting=output_preexisting
            )
            logger.error(
                f"ffmpeg produced no usable MP4 at {output_file}; "
                f"keeping the source recording {file}."
            )
            VideoManagement._preserve_as_flv(file)
            return False

        try:
            os.remove(file)
        except OSError as unlink_error:
            # Conversion itself succeeded. Preserve source honestly without
            # leaving raw FLV bytes in a `_flv.mp4` recordings-list name.
            raw_flv = _renamed(file, ".flv")
            try:
                os.rename(file, raw_flv)
                logger.info(f"Raw source renamed to {raw_flv}; removal failed: {unlink_error}")
            except OSError as rename_error:
                try:
                    os.rename(file, os.fspath(file) + ".partial")
                    logger.info(f"Raw source moved out of *.mp4; removal failed: {unlink_error}")
                except OSError as partial_error:
                    logger.error(
                        f"Converted MP4 exists but raw source could not be removed/renamed: "
                        f"{file}; removal={unlink_error}; rename={rename_error}; partial={partial_error}"
                    )
        logger.info(f"Finished converting {output_path.resolve()}\n")
        return True
