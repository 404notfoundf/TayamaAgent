module tayamaagent.local/diagnose-agent

go 1.24

require (
	gopkg.in/yaml.v3 v3.0.1
	tayamaagent.local/platform v0.0.0
)

require (
	golang.org/x/sys v0.35.0 // indirect
	golang.org/x/text v0.28.0 // indirect
)

replace tayamaagent.local/platform => ../platform
