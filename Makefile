TARGET := armv7-unknown-linux-gnueabihf
BIN_NAME := plato-opds
BUILD_OUT := target/$(TARGET)/release/$(BIN_NAME)
GO_OUT := target/$(TARGET)/release/$(BIN_NAME)

.PHONY: test test-rust build build-go build-rust go-probe go-dependency-probe probe clean


test:
	devcontainer exec --workspace-folder . go test ./...

test-rust:
	devcontainer exec --workspace-folder . cargo test

build: build-go

build-go:
	devcontainer exec --workspace-folder . sh -c 'if ! command -v go >/dev/null 2>&1; then apt-get update && apt-get install -y golang-go; fi'
	devcontainer exec --workspace-folder . gofmt -w cmd/plato-opds/main.go
	devcontainer exec --workspace-folder . env CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 \
		go build -trimpath -ldflags="-s -w" -o $(GO_OUT) ./cmd/plato-opds
	devcontainer exec --workspace-folder . file $(GO_OUT)

build-rust:
	devcontainer exec --workspace-folder . env \
		RUSTFLAGS="-C target-cpu=cortex-a53 -C link-arg=-Wl,-z,stack-size=0 -C link-arg=-fuse-ld=/usr/bin/arm-linux-gnueabihf-ld" \
		cargo zigbuild --release --target $(TARGET).2.16
	devcontainer exec --workspace-folder . file $(BUILD_OUT)

go-probe:
	devcontainer exec --workspace-folder . env CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 \
		go build -trimpath -ldflags="-s -w" -o target/$(TARGET)/release/plato-opds-go-probe ./cmd/launch-probe
	devcontainer exec --workspace-folder . file target/$(TARGET)/release/plato-opds-go-probe

go-dependency-probe:
	devcontainer exec --workspace-folder . gofmt -w cmd/dependency-probe/main.go
	devcontainer exec --workspace-folder . env CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=7 \
		go build -trimpath -ldflags="-s -w" -o target/$(TARGET)/release/plato-opds-go-dependency-probe ./cmd/dependency-probe
	devcontainer exec --workspace-folder . file target/$(TARGET)/release/plato-opds-go-dependency-probe

probe:
	devcontainer exec --workspace-folder . arm-linux-gnueabihf-gcc \
		-static -O2 -Wall -Wextra -o target/$(TARGET)/release/plato-opds-probe tools/launch_probe.c
	devcontainer exec --workspace-folder . file target/$(TARGET)/release/plato-opds-probe

clean:
	devcontainer exec --workspace-folder . cargo clean
