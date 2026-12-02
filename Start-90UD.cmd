@echo off
setlocal
"%~dp0runtime\python\python.exe" -B -X utf8 "%~dp0selfhost\start.py" %*
exit /b %errorlevel%
