@echo off
REM Optional: builds dist\XI Pattern Master\XI Pattern Master.exe so the show PC doesn't need Python.
REM Run on any Windows PC with Python + internet, then copy the dist folder to the show PC.
cd /d "%~dp0"
python -m pip install -r requirements.txt pyinstaller
python -m PyInstaller --noconfirm --windowed --name "XI Pattern Master" xi_pattern_master.py
mkdir "dist\XI Pattern Master\media" 2>nul
echo.
echo Built: dist\XI Pattern Master\  (put media in its media folder)
pause
