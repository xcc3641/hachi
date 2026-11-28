module github.com/xcc3641/hachi/console

go 1.27.3

require (
	github.com/egoist/mygo v0.8.4-0.20261108101141-c8e911e32796
	github.com/xcc3641/hachi v0.0.0-00010101000000-000000000000
)

require (
	github.com/ebitengine/purego v0.11.1 // indirect
	github.com/go-text/typesetting v0.3.5 // indirect
	golang.org/x/image v0.46.0 // indirect
	golang.org/x/net v0.59.0 // indirect
	golang.org/x/text v0.43.0 // indirect
)

replace github.com/xcc3641/hachi => ../

tool github.com/egoist/mygo/cmd/mygo
