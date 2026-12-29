module github.com/opencck/mercurius-connect

go 1.24

// a junction of Windows is a link: the checks of paths resolve it, and Go 1.23 and later would not
godebug winsymlink=0

require github.com/coder/websocket v1.8.15

require github.com/jezek/xgb v1.3.1
