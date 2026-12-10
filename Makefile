BINARY := bin/ailc

.PHONY: build test install clean

# CGO_ENABLED=0 with full symbols (no -s -w stripping, no UPX, no sudo).
# Installs only into user-owned GOBIN / GOPATH/bin.
build:
	CGO_ENABLED=0 go build -o $(BINARY) ./cmd/ailc

test:
	CGO_ENABLED=0 go test -v ./...

install:
	CGO_ENABLED=0 go install ./cmd/ailc

clean:
	rm -rf bin
