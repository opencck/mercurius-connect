module github.com/opencck/mercurius-connect

go 1.24

// a junction of Windows is a link: the checks of paths resolve it, and Go 1.23 and later would not
godebug winsymlink=0

require github.com/coder/websocket v1.8.15

require (
	github.com/fsnotify/fsnotify v1.10.1
	github.com/jezek/xgb v1.3.1
)

require golang.org/x/sys v0.13.0 // indirect
