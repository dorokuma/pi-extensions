module github.com/dorokuma/pi-extensions/go/jev-gate/cmd/jev-mcp

go 1.26

require (
	github.com/Pi-in-Go/PiG/extensions/sdk v0.0.0
	github.com/dorokuma/pi-extensions/go/jev-gate v0.0.0
)

replace (
	github.com/Pi-in-Go/PiG/extensions/sdk => ../../../pigsdk
	github.com/dorokuma/pi-extensions/go/jev-gate => ../..
)
