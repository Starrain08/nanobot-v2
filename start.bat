@echo off
rem ============================================================
rem  nanobot-v2 launcher
rem
rem   double-click start.bat   run the bot (reads bots.yaml)
rem   start.bat -check         run built-in self check
rem   start.bat <args>         pass args through to nanobot
rem
rem  NOTE: keep this file pure ASCII. cmd.exe parses batch files with the
rem  console codepage (GBK on Chinese Windows), so UTF-8 Chinese inside a
rem  .bat can be mangled into commands -- e.g. a "rem" line becomes the
rem  path in it and cmd then reports
rem      The system cannot find the path specified.
rem ============================================================
setlocal enabledelayedexpansion
chcp 65001 >nul
cd /d "%~dp0"

set "BIN=bin\nanobot.exe"
set "EC=0"
set "HOLD="
set "MODE=run"

rem Keep the window open when started by double-click.
if "%~1"=="" set "HOLD=1"

rem A stray double-click can land on the new console and dismiss pause.
rem Wait ~1.5s to consume it, and log start/exit to logs\start.log.
if defined HOLD (
  if not exist "logs" mkdir "logs"
  echo [%date% %time%] start>>"logs\start.log"
  ping -n 2 127.0.0.1 >nul
)

if /i "%~1"=="-check" set "MODE=check"
if /i "%~1"=="check" set "MODE=check"
if not "%~1"=="" if /i not "%~1"=="-check" if /i not "%~1"=="check" set "MODE=args"

rem ---- build (fall back to prebuilt binary when go is missing) ----
where go >nul 2>nul
if errorlevel 1 (
  if exist "%BIN%" (
    echo [!] go not found, using prebuilt %BIN%
    goto :dispatch
  )
  echo [x] go not found and %BIN% is missing
  echo     install Go 1.26+ ^(go.mod^) or build once on a machine that has it
  set "EC=1"
  goto :finish
)

if exist "cmd\nanobot\main.go" (
  echo [*] sync plugin priority table ...
  go generate ./plugin/prio
  if errorlevel 1 (
    echo [x] priority table sync failed
    set "EC=1"
    goto :finish
  )
)

echo [*] build %BIN% ...
if not exist "bin" mkdir "bin"
set "BUILDLOG=bin\build.log"
go build -o "%BIN%" ./cmd/nanobot 2>"%BUILDLOG%"
if errorlevel 1 (
  findstr /c:"no required module provides package" "%BUILDLOG%" >nul 2>nul
  if not errorlevel 1 (
    echo [*] new plugin dependency detected, running go mod tidy ...
    go mod tidy
    go build -o "%BIN%" ./cmd/nanobot
    if errorlevel 1 (
      echo [x] still failing after dependency install
      set "EC=1"
      goto :finish
    )
  ) else (
    type "%BUILDLOG%"
    echo [x] build failed, see the errors above
    set "EC=1"
    goto :finish
  )
)
echo [*] build ok

:dispatch
if /i "%MODE%"=="check" goto :check
if /i "%MODE%"=="args" goto :passthrough
goto :run

:check
echo [*] running self check ... (no bots.yaml needed; uses built-in demo bot)
"%BIN%" -check
set "EC=!errorlevel!"
if "!EC!"=="0" (echo [*] self check PASS) else (echo [x] self check FAILED, exit code !EC!)
goto :finish

:run
if not exist "bots.yaml" (
  if not exist "bots.yaml.example" (
    echo [x] bots.yaml missing and no bots.yaml.example
    set "EC=1"
    goto :finish
  )
  copy /y "bots.yaml.example" "bots.yaml" >nul
  echo [!] generated bots.yaml from the template
  echo     fill in app_id / secret / super_openids, then run again
  set "EC=1"
  goto :finish
)
findstr /c:"102000001" bots.yaml >nul 2>nul
if not errorlevel 1 (
  echo [!] bots.yaml still has placeholder app_id, please edit it first
  set "EC=1"
  goto :finish
)
rem prefetch is done inside the bot (prefetch.Start); to warm cache manually: %BIN% -prefetch
echo [*] starting bot  ^(Ctrl+C to quit^)
"%BIN%" -config bots.yaml
set "EC=!errorlevel!"
goto :finish

:passthrough
"%BIN%" %*
set "EC=!errorlevel!"
goto :finish

:finish
if defined HOLD (
  echo [%date% %time%] exit !EC!>>"logs\start.log"
  echo.
  echo ------------------------------------------------
  echo finished ^(exit code !EC!^). press any key to close ...
  pause
)
exit /b %EC%
