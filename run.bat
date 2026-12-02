@echo off
cd /d "%~dp0"
python xi_pattern_master.py
if errorlevel 1 pause
