.PHONY: build install test test-live clean

BINARY := doc-bridge
INSTALL_DIR ?= $(HOME)/.local/bin

build:
	CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o bin/$(BINARY) ./cmd/doc-bridge

install: build
	install -d $(INSTALL_DIR)
	install -m 755 bin/$(BINARY) $(INSTALL_DIR)/$(BINARY)

test:
	go test -v ./...

test-live:
	go test -v -count=1 ./internal/siyuan ./internal/feishu

clean:
	rm -rf bin
