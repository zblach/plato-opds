# plato-opds
A fetcher hook for the [Plato](https://github.com/baskerville/plato) document reader that syncs
an e-reader with an [OPDS](https://en.wikipedia.org/wiki/Open_Publication_Distribution_System) catalogue.

## Motivation
I wanted to be able to sync my e-reader with my [calibre-web](https://github.com/janeczku/calibre-web) library so that
any new books/documents I add are downloaded automatically.

This project makes no guarantees to be OPDS spec-compliant and your milage may vary.

Pre-built binaries can be found on the [releases](https://github.com/zblach/plato-opds/releases) page. Each build is also
available as an artifact from the repository's GitHub Actions run. Version tags starting with `v` publish a GitHub
Release with the binary and its SHA-256 checksum.

## Usage

1. Build the `plato-opds` binary and place it in Plato's bin directory (usually `/mnt/onboard/.adds/plato/bin/opds`)
2. Rename `Settings-sample.toml` to `Settings.toml` and place it alongside the binary. Configure your servers and tweak
settings how you like.
3. Add a hook to Plato's own `Settings.toml` that looks like the following:
```toml
[[libraries.hooks]]
path = "OPDS"
program = "bin/opds/plato-opds"
sort-method = "added"
first-column = "title-and-author"
second-column = "progress"
```
4. Whenever the `OPDS` folder is opened, this hook will check if there are any books that haven't been downloaded
and will fetch them if need be.

On each sync, the hook searches the selected Plato folder and matches existing books by their OPDS entry ID and the
chosen file format. When a match exists, it sends updated title, author, and year metadata back to Plato without
downloading the book again. Plato's local reading state is carried through that metadata update.

## Building
Build the static ARMv7 binary in the devcontainer:
```shell
make build
```

The result is `target/armv7-unknown-linux-gnueabihf/release/plato-opds`, ready to replace the hook binary. The Go build uses `GOOS=linux GOARCH=arm GOARM=7 CGO_ENABLED=0`, so the binary does not require the Kobo's GLIBC. It combines the device's trust store with embedded Mozilla public roots for HTTPS. The devcontainer installs Go if it is not already present.

For a server using a private CA, add `ca-certificate-file = "certs/server-ca.pem"` to that server's table in `Settings.toml` and place the PEM CA certificate at that path. Relative paths are resolved from `Settings.toml`; the additional CA is applied only to that server. Certificate and hostname verification remain enabled.

The previous Rust implementation remains available with:
```shell
make build-rust
```

### Debugging in the devcontainer
You can run the program in the devcontainer without installing it on the reader. It accepts the same four hook arguments, and environment variables let you point it at a local settings file and capture trace/error output:

```shell
devcontainer exec --workspace-folder . env \
  PLATO_OPDS_SETTINGS=/workspaces/plato-opds/Settings.toml \
  PLATO_OPDS_TRACE=/tmp/plato-opds-trace.log \
  PLATO_OPDS_ERROR=/tmp/plato-opds-error.txt \
  go run ./cmd/plato-opds <library-path> <download-path> true true
```

The arguments are the library path, download path, Wi-Fi status, and online status. The trace and error files are written inside the container. On the reader, the default trace path is `/mnt/onboard/.adds/plato/opds_trace.log`; an `OPDS sync started` notification and timestamped trace entry indicate that the hook launched. Run `make test` for the Go package checks.

To run the ARM build under emulation, first run `make build`, then use:

```shell
devcontainer exec --workspace-folder . env \
  PLATO_OPDS_SETTINGS=/workspaces/plato-opds/Settings.toml \
  PLATO_OPDS_TRACE=/tmp/plato-opds-trace.log \
  PLATO_OPDS_ERROR=/tmp/plato-opds-error.txt \
  qemu-arm -cpu max \
  target/armv7-unknown-linux-gnueabihf/release/plato-opds \
  <library-path> <download-path> true true
```

`Settings.toml` is ignored by Git so a local copy with server credentials won’t be added accidentally.

# Acknowledgements
This hook is based on the work done for the built-in [Plato article fetcher](https://github.com/baskerville/plato/blob/master/crates/fetcher/src/main.rs).
The license of which is included below.

```
Plato -- Document reader for the Kobo e-ink devices.
Copyright (C) 2017 Bastien Dejean.

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <http://www.gnu.org/licenses/>.
```
