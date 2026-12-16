TARGET := armv7-unknown-linux-gnueabihf
BIN_NAME := plato-opds
GO_OUT := target/$(TARGET)/release/$(BIN_NAME)

.PHONY: test build build-go clean


test:
	devcontainer exec --workspace-folder . go test ./...

build: build-go

build-go:
	devcontainer exec --workspace-folder . sh ./scripts/build-armv7.sh $(GO_OUT)
	devcontainer exec --workspace-folder . file $(GO_OUT)

clean:
	devcontainer exec --workspace-folder . rm -rf target
