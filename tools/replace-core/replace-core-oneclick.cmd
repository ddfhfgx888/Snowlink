@echo off
rem snowlink: double-click to replace the cores of installed clients (admin prompt), then import a link.
powershell.exe -NoProfile -ExecutionPolicy Bypass -File "%~dp0replace-core.ps1" -OneClick %*
