module claude-keeper

go 1.27.2

require (
	fyne.io/systray v1.12.2
	github.com/gogpu/gogpu v0.54.1
	github.com/gogpu/ui v0.1.55
	golang.org/x/sys v0.50.0
)

require (
	github.com/coregx/signals v0.1.1 // indirect
	github.com/go-webgpu/goffi v0.6.8 // indirect
	github.com/go-webgpu/webgpu v0.5.5 // indirect
	github.com/godbus/dbus/v5 v5.1.0 // indirect
	github.com/gogpu/gg v0.52.6 // indirect
	github.com/gogpu/gpucontext v0.31.3 // indirect
	github.com/gogpu/gputypes v0.8.2 // indirect
	github.com/gogpu/naga v0.21.4 // indirect
	github.com/gogpu/wgpu v0.34.9 // indirect
	golang.org/x/image v0.45.0 // indirect
	golang.org/x/text v0.41.0 // indirect
)

replace fyne.io/systray => ./third_party/systray
