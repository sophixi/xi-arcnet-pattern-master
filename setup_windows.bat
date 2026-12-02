@echo off
REM Run once while online. Needs Python 3.10+ from python.org with "Add python.exe to PATH" checked.
cd /d "%~dp0"
python -m pip install --upgrade pip
python -m pip install -r requirements.txt
echo.
echo Done. The PC can go offline now. Double-click run.bat to start XI Pattern Master.
pause
