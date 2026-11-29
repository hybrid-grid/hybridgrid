@echo off
rem Thin launcher: runs setup-worker.ps1 next to this file, bypassing the
rem execution policy for this one invocation. All arguments are passed through
rem as PowerShell parameters, e.g.:
rem   setup-worker.cmd -Coordinator 192.168.1.10:9000
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0setup-worker.ps1" %*
exit /b %ERRORLEVEL%
