module example.com/app

go 1.22

require (
	golang.org/x/net v0.7.0
	github.com/acme/internal v1.2.0
	example.com/local v0.0.0
)

require golang.org/x/text v0.3.7 // indirect

replace example.com/local => ../local

replace github.com/old/lib => github.com/new/lib v1.5.0
