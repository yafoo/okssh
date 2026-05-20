@REM go install github.com/akavel/rsrc@latest
rsrc -ico frontend/favicon.ico -o rsrc_windows_amd64.syso
go build .
del rsrc_windows_amd64.syso
upx --best --lzma okssh.exe