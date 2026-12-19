GO ?= go
PREFIX ?= $(HOME)/.local
BINDIR ?= $(PREFIX)/bin

.PHONY: build install clean test fmt vet
build:
	$(GO) build -trimpath -o bin/arena-jail ./cmd/arena-jail
install: build
	install -d "$(DESTDIR)$(BINDIR)"
	install -m 0755 bin/arena-jail "$(DESTDIR)$(BINDIR)/arena-jail"
clean:
	rm -rf bin
	rm -f coverage.out
test:
	$(GO) test -race ./...
	python3 -m unittest discover -s scripts -p 'test_*.py'
fmt:
	$(GO) fmt ./...
vet:
	$(GO) vet ./...
