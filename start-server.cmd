@echo off
rem Run the router-matter daemon on Windows with this project layout.
rem Usage: start-server.cmd [config path]  (default: config\config.json)
setlocal
chcp 65001 >nul
cd /d "%~dp0"

set "CONFIG=%~1"
if "%CONFIG%"=="" set "CONFIG=config\config.json"

set "BIN="
if exist "router-matter.exe" set "BIN=router-matter.exe"
if not defined BIN if exist "dist\router-matter-windows-amd64.exe" set "BIN=dist\router-matter-windows-amd64.exe"

if not defined BIN (
  where go >nul 2>nul
  if not errorlevel 1 (
    echo Building router-matter.exe ...
    go build -trimpath -o router-matter.exe ./cmd/router-matter
    if not errorlevel 1 set "BIN=router-matter.exe"
  )
)

if not defined BIN (
  echo.
  echo router-matter.exe not found.
  echo Build it with:  go build -o router-matter.exe ./cmd/router-matter
  echo or take a ready binary from the dist folder.
  echo.
  pause
  exit /b 1
)

echo Starting %BIN% with config %CONFIG%
echo Panel: http://127.0.0.1:8787   Stop: Ctrl+C
echo.
"%BIN%" run -config "%CONFIG%"
set "CODE=%errorlevel%"
echo.
echo Server exited with code %CODE%.
pause
exit /b %CODE%