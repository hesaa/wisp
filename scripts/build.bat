@echo off
rem Builds the release wisp.exe at the repository root, from any working directory.
rem The built-in GIPHY key comes from WISP_GIPHY_KEY, else the first line of giphy.key at the
rem repository root; it is never printed. Exits with go build's exit code.
setlocal
pushd "%~dp0.." || exit /b 1
set "KEY=%WISP_GIPHY_KEY%"
if not defined KEY if exist giphy.key set /p KEY=<giphy.key
if not defined KEY echo build.bat: no GIPHY key found, building without one (a key can be set in Settings).
rem Running copies lock the files, so close them first; quiet when they are not running.
rem Closing wisp-mcp.exe drops any MCP client using it until that client reconnects.
taskkill /f /im wisp.exe /im wisp-mcp.exe >nul 2>&1
go build -trimpath -ldflags="-H windowsgui -s -w -X main.giphyKey=%KEY%" -o wisp.exe ./cmd/wisp
set ERR=%ERRORLEVEL%
if %ERR% neq 0 (
	popd
	exit /b %ERR%
)
go build -trimpath -ldflags="-s -w" -o wisp-mcp.exe ./cmd/wisp-mcp
set ERR=%ERRORLEVEL%
popd
exit /b %ERR%
