# Android port (paused)

**Android development is paused until further notice.** The maintainer does not have an Android device to test on, and the port cannot move forward without one: the make-or-break questions (whether TikTok accepts an Android TLS identity, whether a phone survives a 3-hour background recording, whether on-device FLV to MP4 conversion works) all need a real device, and there are zero testers available right now.

The work done so far is not being thrown away. If you want to pick it up, everything you need is in the repo:

- `docs/research-android-version.md` — the full plan: goal and non-goals, current-state inventory of the Windows app, feature-parity matrix, architecture comparison (Native Kotlin vs Flutter vs Capacitor vs Python-reuse) with a single recommended stack, module-by-module port map, phased plan, testing strategy, risks, and an open-questions list.
- `docs/android-spike-results.md` — what the spikes proved and what they did not. The timestamp normaliser logic (the part most likely to be wrong) is verified on desktop in both Python and Kotlin. The TLS-identity, background-recording, and on-device conversion questions are still open and need a real phone.
- `android/spikes/` — three throwaway spike projects with their own READMEs and pass/fail criteria: `s1-okhttp/` (TLS identity, runnable on a phone today), `s2-s4-fgs-saf/` (foreground-service recording plus scoped storage, builds to an APK), and `s3-flv/` (FLV demux and timestamp normalisation).

If you have an Android phone and want to continue, open an [issue](https://github.com/fervids/Live-Recorder-Studio/issues) with your phone model and Android version, and the maintainer will point you at the spikes. You do not need to be a developer; running a spike and reporting "I expected X, got Y" with a screenshot is enough. A weekend with one device unblocks the whole port.