TikTok Live Recorder Studio
===========================

A local Windows app for previewing and recording TikTok live streams.
No app account needed. Recordings are saved on this PC and never uploaded.
Usage telemetry is on by default and includes the creators you track. Turn it
off in Settings > Privacy > Send usage telemetry.

QUICK START
-----------
1. Keep this folder together. TikTokLiveRecorder.exe needs the _internal folder.
2. Run TikTokLiveRecorder.exe.
3. Type @username (or paste a live/profile link) in the box at the top.
4. Press Enter, preview the stream, then click Record.

Windows 10/11 and the WebView2 Runtime are required. WebView2 ships with
Microsoft Edge on almost every PC. If the window does not open, install the
WebView2 Runtime from Microsoft.

COOKIES
-------
TikTok usually hides live status from requests without cookies. Open the
Cookies page (Alt+3) and use "Start cookie helper" once. Live detection and
recording are much more reliable after that.

FILES IN THIS FOLDER
--------------------
TikTokLiveRecorder.exe   the app
_internal\               runtime files; do not move or delete
licenses\                app, FFmpeg and third-party license information
README.txt               this file

YOUR DATA
---------
Settings/database:  %LOCALAPPDATA%\TikTokLiveRecorder\
Recordings:         %USERPROFILE%\Videos\TikTokRecorder\  (configurable)

To uninstall, delete this folder. Your settings and recordings live in the two
locations above; remove those too only if you want to erase them.

VERIFYING A DOWNLOAD
--------------------
Only download releases from:
https://github.com/fervids/Live-Recorder-Studio/releases

Each release zip has a .sha256 checksum beside it. To verify in PowerShell:

  (Get-FileHash .\TikTokLiveRecorder-vX.Y.Z-win64.zip -Algorithm SHA256).Hash
  Get-Content .\TikTokLiveRecorder-vX.Y.Z-win64.zip.sha256

The hash must match the first value in the checksum file.

HELP
----
Documentation, issues and new releases:
https://github.com/fervids/Live-Recorder-Studio

FFmpeg is bundled and distributed under the GNU General Public License;
see licenses\FFMPEG-LICENSE.txt.
