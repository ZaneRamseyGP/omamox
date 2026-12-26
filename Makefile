GO ?= go
PREFIX ?= /usr/local
VERSION ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo dev)
LDFLAGS := -s -w -X omamox/internal/cli.Version=$(VERSION)

.PHONY: build app test vet install clean

build:
	@mkdir -p bin
	$(GO) build -trimpath -ldflags="$(LDFLAGS)" -o bin/omamox ./cmd/omamox

app:
	cmake -S app -B app/build -DCMAKE_BUILD_TYPE=Release
	cmake --build app/build -j4

test:
	$(GO) test -count=1 -race ./...

vet:
	$(GO) vet ./...

install: build
	install -Dm755 bin/omamox $(DESTDIR)$(PREFIX)/bin/omamox
	install -Dm755 packaging/arch/omarchy-vm $(DESTDIR)$(PREFIX)/bin/omarchy-vm

clean:
	rm -rf bin omamox coverage.out
