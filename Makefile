all: build

build:
	go build -o bin/erwtensoep ./cmd

.PHONY: plugin
plugin:
	go build -o plugins/erwtensoep/bin/erwtensoep ./cmd

test:
	go test ./...

.PHONY: test-filegen
test-filegen:
	go test ./cmd -run '^TestFilegenRegression$$' -count=1 -v

vet:
	go vet ./...
