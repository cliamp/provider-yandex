.PHONY: build test check install

build:
	cliamp plugins build .

test:
	go test ./...

check: test build
	cliamp plugins check yandex.wasm
	cliamp plugins test yandex.wasm

install: check
	cliamp plugins install ./yandex.wasm
