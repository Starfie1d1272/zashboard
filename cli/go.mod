module github.com/Starfie1d1272/zashboard/cli

go 1.26.0

require (
	github.com/Microsoft/go-winio v0.6.4
	github.com/Starfie1d1272/zashboard/recorder v0.0.0
	github.com/coder/websocket v1.8.14
	golang.org/x/sys v0.49.0
)

require go.yaml.in/yaml/v3 v3.0.4

require github.com/klauspost/compress v1.21.0 // indirect

replace github.com/Starfie1d1272/zashboard/recorder => ../recorder
