module github.com/dhananjay6561/kaya/services/extract

go 1.26.0

replace (
	github.com/dhananjay6561/kaya/contracts => ../../contracts
	github.com/dhananjay6561/kaya/kit => ../../kit
)

require (
	github.com/dhananjay6561/kaya/contracts v0.0.0-00010101000000-000000000000
	github.com/dhananjay6561/kaya/kit v0.0.0
	golang.org/x/image v0.49.0
)

require (
	github.com/santhosh-tekuri/jsonschema/v6 v6.0.3 // indirect
	golang.org/x/text v0.45.0 // indirect
)
