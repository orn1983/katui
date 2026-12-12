GO ?= go
PREFIX ?= $(HOME)/.local
BINDIR ?= $(PREFIX)/bin

.PHONY: build install portable linux-portable

build:
	mkdir -p bin
	$(GO) build -o bin/katui .

portable: linux-portable

linux-portable:
	mkdir -p bin
	CGO_ENABLED=0 GOOS=linux GOARCH=amd64 $(GO) build -o bin/katui-linux-amd64 .

install: build
	install -d "$(DESTDIR)$(BINDIR)"
	install -m 0755 bin/katui "$(DESTDIR)$(BINDIR)/katui"

.PHONY: web
web:
	mkdir -p bin
	$(GO) build -o bin/katui-web ./cmd/katui-web
