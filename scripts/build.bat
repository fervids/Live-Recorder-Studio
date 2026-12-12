@echo off
setlocal
cd /d "%~dp0.."

rem --- keep build output tidy: intermediate logs live in %TEMP%, not the tree ---
set "BUILD_TEST_LOG=%TEMP%\tiktok-build-tests.log"
set "BUILD_PYI_LOG=%TEMP%\tiktok-build-pyinstaller.log"

rem --- find the build Python: prefer the local venv, fall back to py -3 ---
set "PY="
if exist ".venv\Scripts\python.exe" set "PY=.venv\Scripts\python.exe"
if not defined PY (
  python -c "import sys" >nul 2>nul
  if not errorlevel 1 set "PY=python"
)
if not defined PY (
  py -3 -c "import sys" >nul 2>nul
  if not errorlevel 1 set "PY=py -3"
)
if not defined PY (
  echo.
  echo [!] Python 3.11+ was not found. Create a local .venv or install Python
  echo     from https://www.python.org/downloads/ and make sure "py -3" works.
  goto :fail
)

%PY% -c "import sys; raise SystemExit(0 if sys.version_info >= (3, 11) else 1)" >nul 2>nul
if errorlevel 1 (
  echo.
  echo [!] Python 3.11 or newer is required for this build.
  goto :fail
)

rem --- read the version from pyproject.toml so tags/releases stay in sync ---
set "APP_VERSION="
set "VERSION_FILE=%TEMP%\tiktok-recorder-build-version.txt"
if exist "%VERSION_FILE%" del /q "%VERSION_FILE%" >nul 2>nul
%PY% -c "import tomllib,pathlib;pathlib.Path(r'%VERSION_FILE%').write_text(tomllib.load(open('pyproject.toml','rb'))['project']['version'])" >nul 2>nul
if exist "%VERSION_FILE%" set /p APP_VERSION=<"%VERSION_FILE%"
if exist "%VERSION_FILE%" del /q "%VERSION_FILE%" >nul 2>nul
if not defined APP_VERSION set "APP_VERSION=7.7.12"

rem --- test builds say so in the app --------------------------------------
rem A build made from the "testing" branch is a test build: CI ships those as
rem download artifacts only, never to Releases. When that happens the build
rem bakes a marker into the bundle (build.spec watches TLR_TEST_BUILD) and
rem the app shows an explicit TEST BUILD notice. The variable follows the
rem same truthy contract as build.spec and server.test_build(): only
rem 1/true/yes/on enable the tag. Every other value — including leftovers an
rem earlier test run may have left in the shell — disables it, so an official
rem main/release build can never inherit the notice by accident.
set "TLR_BUILD_BRANCH="
for /f "delims=" %%B in ('git rev-parse --abbrev-ref HEAD 2^>nul') do set "TLR_BUILD_BRANCH=%%B"
rem Snapshot the request before this script rewrites the variable.
set "TLR_REQUEST=%TLR_TEST_BUILD%"
set "TLR_TEST_BUILD=0"
rem A testing-branch build announces itself only when no explicit request
rem was given: an explicit value — 0/false/no/off or plain junk left in the
rem shell — must keep the notice off.
if not defined TLR_REQUEST if /I "%TLR_BUILD_BRANCH%"=="testing" set "TLR_TEST_BUILD=1"
rem An explicit truthy request wins on any branch; everything else stays OFF.
for %%V in (1 true yes on) do if /I "%TLR_REQUEST%"=="%%V" set "TLR_TEST_BUILD=1"
if /I "%TLR_TEST_BUILD%"=="1" (
  echo [i] Test build: the packaged app will show an explicit TEST BUILD notice.
) else (
  echo [i] Official build: no test-build notice will be baked into the package.
)

rem --- PyInstaller is an optional dependency, not a runtime requirement ---
%PY% -c "import PyInstaller" >nul 2>nul
if errorlevel 1 (
  echo.
  echo [!] PyInstaller is not installed for %PY%.
  echo     Install it with:  %PY% -m pip install pyinstaller
  echo     or with all build extras:  %PY% -m pip install -e ".[build]"
  goto :fail
)

rem --- preflight: run the unit tests unless SKIP_TESTS=1 ---
rem Tests must never send telemetry: the suite exercises AppState start/
rem shutdown, which would otherwise flush events to the production
rem collector from this build machine (setlocal isolates the change).
set "TLR_TELEMETRY=0"
if /I "%SKIP_TESTS%"=="1" goto :skip_tests
echo [1/3] Running unit tests...
if exist "%BUILD_TEST_LOG%" del /q "%BUILD_TEST_LOG%" >nul 2>nul
set "UNITTEST_RC=0"
%PY% -m unittest discover -s tests -t . >"%BUILD_TEST_LOG%" 2>&1
set "UNITTEST_RC=%ERRORLEVEL%"
rem Interpreter teardown can drag a passing run up: some Windows Pythons
rem close a stdio fd during shutdown long after the suite finished, which
rem makes the process report failure even though unittest said "OK". When
rem the exit code disagrees, trust the unittest verdict line. Written as
rem &&-chained single lines on purpose: inside a parenthesized cmd block the
rem %VAR% expansions are fixed at parse time, so this gate must stay
rem block-free.
if %UNITTEST_RC% NEQ 0 findstr /B /C:"OK (" "%BUILD_TEST_LOG%" >nul && set "UNITTEST_RC=0"
if %UNITTEST_RC% NEQ 0 findstr /B /C:"FAILED (" "%BUILD_TEST_LOG%" >nul && set "UNITTEST_RC=1"
if %UNITTEST_RC% NEQ 0 goto :tests_failed
echo [i] Unit tests passed.
goto :skip_tests

:tests_failed
echo [!] Unit tests failed; build aborted.
echo     Full log: %BUILD_TEST_LOG%
powershell -NoProfile -Command "Get-Content -LiteralPath '%BUILD_TEST_LOG%' -Tail 50"
goto :fail

:skip_tests

echo [2/3] Building the windowed one-folder app with PyInstaller...
if exist "%BUILD_PYI_LOG%" del /q "%BUILD_PYI_LOG%" >nul 2>nul
%PY% -m PyInstaller --noconfirm --clean build.spec >"%BUILD_PYI_LOG%" 2>&1
if errorlevel 1 (
  echo [!] PyInstaller failed; see the log below.
  echo     Full log: %BUILD_PYI_LOG%
  powershell -NoProfile -Command "Get-Content -LiteralPath '%BUILD_PYI_LOG%' -Tail 60"
  goto :fail
)
echo [i] PyInstaller build succeeded.
if not exist "dist\TikTokLiveRecorder\TikTokLiveRecorder.exe" (
  echo [!] PyInstaller did not produce dist\TikTokLiveRecorder\TikTokLiveRecorder.exe.
  goto :fail
)

rem --- optional Authenticode signing (set SIGNING_CERTIFICATE + SIGNING_CERT_PASSWORD) ---
rem A signed exe is what removes the "Unknown publisher" SmartScreen warning and
rem lets users confirm the publisher in the file's Properties dialog. Unsigned
rem builds are still produced, but they cannot prove who published them.
if not defined SIGNING_CERTIFICATE goto :sign_done
if not exist "%SIGNING_CERTIFICATE%" goto :sign_missing
where signtool >nul 2>nul
if errorlevel 1 goto :sign_no_tool
echo [i] Signing TikTokLiveRecorder.exe with the configured certificate...
signtool sign /f "%SIGNING_CERTIFICATE%" /p "%SIGNING_CERT_PASSWORD%" /fd SHA256 /tr http://timestamp.digicert.com /td SHA256 "dist\TikTokLiveRecorder\TikTokLiveRecorder.exe"
if errorlevel 1 goto :sign_failed
echo [i] Executable signed and timestamped.
goto :sign_done
:sign_missing
echo [!] SIGNING_CERTIFICATE was set but the file was not found: %SIGNING_CERTIFICATE%
goto :fail
:sign_no_tool
echo [!] signtool.exe was not found on PATH; cannot sign the executable.
goto :fail
:sign_failed
echo [!] Authenticode signing failed; refusing to publish an unverified build.
goto :fail
:sign_done

rem --- stage the package ----------------------------------------------------
echo [3/3] Staging the package...
rem Test output goes into a folder name that can never be mistaken for an
rem official release: official main/tag builds never carry the TEST BUILD tag.
if /I "%TLR_TEST_BUILD%"=="1" (
  set "STAGE=dist\TikTokLiveRecorder-TESTING-v%APP_VERSION%-win64"
) else (
  set "STAGE=dist\TikTokLiveRecorder-v%APP_VERSION%-win64"
)
if exist "%STAGE%" rmdir /s /q "%STAGE%"
if errorlevel 1 goto :fail
mkdir "%STAGE%"
if errorlevel 1 goto :fail
xcopy /e /i /y /q "dist\TikTokLiveRecorder\*" "%STAGE%\" >nul
if errorlevel 1 goto :fail

rem Visible release layout: the exe, one README, one licenses folder and the
rem runtime folder. Logos live inside the exe/bundle, not loose at the root.
mkdir "%STAGE%\licenses"
if errorlevel 1 goto :fail
copy /y "docs\distribution\README.txt" "%STAGE%\README.txt" >nul
if errorlevel 1 goto :fail
copy /y "LICENSE" "%STAGE%\licenses\LICENSE.txt" >nul
if errorlevel 1 goto :fail
copy /y "docs\distribution\THIRD-PARTY-NOTICES.txt" "%STAGE%\licenses\THIRD-PARTY-NOTICES.txt" >nul
if errorlevel 1 goto :fail

rem --- refuse mislabeled output ---------------------------------------------
rem The marker is baked into _internal only for flagged builds. Stop before
rem packaging if the staged bundle disagrees: an official release carrying
rem the notice, or a test build missing it, is worse than a failed build.
if /I "%TLR_TEST_BUILD%"=="1" (
  if not exist "%STAGE%\_internal\gui\webapp\test_build" (
    echo [!] Test build finished without its test_build marker; refusing to stage it.
    goto :fail
  )
) else (
  if exist "%STAGE%\_internal\gui\webapp\test_build" (
    echo [!] The official package picked up a test_build marker; refusing to ship it.
    echo     Unset TLR_TEST_BUILD in this shell and rebuild.
    goto :fail
  )
)

rem FFmpeg is optional in the bundle; copy its license when the binaries and
rem their license file are available next to the configured bin directory.
if /I "%SKIP_FFMPEG%"=="1" goto :ffmpeg_license_done
if defined TIKTOK_BUILD_FFMPEG_DIR (
  set "FFMPEG_DIR=%TIKTOK_BUILD_FFMPEG_DIR%"
  goto :ffmpeg_dir_ready
)
rem WinGet keeps Gyan.FFmpeg under a versioned folder. Find it dynamically
rem instead of pinning one version (and one user's path) in the build script.
for /d %%P in ("%LOCALAPPDATA%\Microsoft\WinGet\Packages\Gyan.FFmpeg_*") do (
  for /d %%V in ("%%~fP\ffmpeg-*") do (
    if exist "%%~fV\bin\ffmpeg.exe" set "FFMPEG_DIR=%%~fV\bin"
  )
)
if not defined FFMPEG_DIR goto :ffmpeg_license_missing

:ffmpeg_dir_ready
for %%D in ("%FFMPEG_DIR%\..") do set "FFMPEG_PARENT=%%~fD"
if not exist "%FFMPEG_PARENT%\LICENSE" goto :ffmpeg_license_missing
copy /y "%FFMPEG_PARENT%\LICENSE" "%STAGE%\licenses\FFMPEG-LICENSE.txt" >nul
if errorlevel 1 goto :fail
goto :ffmpeg_license_done

:ffmpeg_license_missing
rem Shipping FFmpeg without its GPL text is not acceptable.
if exist "%STAGE%\_internal\ffmpeg.exe" (
  echo [!] FFmpeg was bundled but its license file was not found.
  echo     Set TIKTOK_BUILD_FFMPEG_DIR to the folder containing ffmpeg.exe
  echo     and rebuild, or set SKIP_FFMPEG=1 to build without FFmpeg.
  goto :fail
)

:ffmpeg_license_done
rem --- verify the visible package layout -----------------------------------
for %%F in (TikTokLiveRecorder.exe README.txt licenses\LICENSE.txt licenses\THIRD-PARTY-NOTICES.txt) do (
  if not exist "%STAGE%\%%F" (
    echo [!] The staged package is missing %%F.
    goto :fail
  )
)

if exist "%STAGE%.zip" del /q "%STAGE%.zip"
if errorlevel 1 goto :fail
rem Archive the folder itself: extracting the zip produces one tidy
rem TikTokLiveRecorder-vX.Y.Z-win64 directory instead of loose files.
powershell -NoProfile -ExecutionPolicy Bypass -Command "Compress-Archive -Path '%STAGE%' -DestinationPath '%STAGE%.zip' -Force"
if errorlevel 1 (
  echo [!] Failed to create %STAGE%.zip.
  goto :fail
)

rem --- publish the SHA-256 checksum the in-app updater requires ---
rem Format matches `sha256sum`: "<64 hex chars>  <archive file name>".
echo [i] Writing SHA-256 checksum for the release archive...
powershell -NoProfile -ExecutionPolicy Bypass -Command "$zip = '%STAGE%.zip'; $hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $zip).Hash.ToLowerInvariant(); $line = $hash + '  ' + (Split-Path -Leaf $zip); Set-Content -LiteralPath ($zip + '.sha256') -Value $line -Encoding ascii -NoNewline"
if errorlevel 1 goto :fail
if not exist "%STAGE%.zip.sha256" (
  echo [!] Failed to create the release checksum file.
  goto :fail
)

rem --- remove intermediate build clutter, keeping only the release artifacts ---
if exist "dist\TikTokLiveRecorder" rmdir /s /q "dist\TikTokLiveRecorder"
if exist "build" rmdir /s /q "build"
if exist "%BUILD_PYI_LOG%" del /q "%BUILD_PYI_LOG%" >nul 2>nul

echo.
echo [OK] Build complete.
echo      Folder: %STAGE%\
echo      Layout: TikTokLiveRecorder.exe + README.txt + licenses\ + _internal\
echo      Archive: %STAGE%.zip
echo      Checksum: %STAGE%.zip.sha256
echo If ffmpeg.exe was not bundled, recording conversion needs an external
echo ffmpeg on PATH or configured in Settings; preview still works.
exit /b 0

:fail
set "RC=%errorlevel%"
if "%RC%"=="0" set "RC=1"
echo.
echo [FAILED] Build failed with error code %RC%.
call :pause_if_interactive
exit /b %RC%

:pause_if_interactive
rem Do not hang scripted/CI runs (cmd /c ...); pause only in a plain shell.
echo %CMDCMDLINE% | find /i "/c" >nul
if errorlevel 1 pause
exit /b 0
