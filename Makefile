PREFIX ?= $(HOME)/.local
APPDIR  = $(PREFIX)/share/applications
ICONDIR = $(PREFIX)/share/icons/hicolor
VERSION = $(shell sed -n 's/^pkgver=//p' packaging/arch/PKGBUILD)
# The file name matches the launcher Szmelc Core writes per user.
LAUNCHER = szmelc-wrapi.desktop
# DESKTOP=1 makes `make install` also put a shortcut on the desktop.
DESKTOP ?=

.PHONY: build install desktop-shortcut test clean

build:
	CGO_ENABLED=0 go build -trimpath -mod=vendor -ldflags "-s -w -X main.version=$(VERSION)" -o wrapi ./cmd/wrapi

# The launcher gets the full path of the binary: the PATH of a desktop session
# often lacks ~/.local/bin.
install: build
	install -Dm755 wrapi "$(PREFIX)/bin/wrapi"
	install -d "$(APPDIR)"
	sed -E '/^(Try)?Exec=/s,wrapi( |$$),$(PREFIX)/bin/wrapi\1,g' packaging/desktop/$(LAUNCHER) > "$(APPDIR)/$(LAUNCHER)"
	install -Dm644 packaging/desktop/wrapi.svg "$(ICONDIR)/scalable/apps/wrapi.svg"
	for s in 256 128 64 32; do install -Dm644 packaging/desktop/wrapi-$$s.png "$(ICONDIR)/$${s}x$$s/apps/wrapi.png" || exit 1; done
	@if [ "$(DESKTOP)" = 1 ]; then $(MAKE) --no-print-directory desktop-shortcut; fi

# Copies the installed launcher to the desktop.
desktop-shortcut:
	@src="$(APPDIR)/$(LAUNCHER)"; [ -f "$$src" ] || src=/usr/share/applications/$(LAUNCHER); \
	[ -f "$$src" ] || { echo "no launcher installed yet: run make install first" >&2; exit 1; }; \
	dir=$$(xdg-user-dir DESKTOP 2>/dev/null); dir=$${dir:-$$HOME/Desktop}; \
	install -Dm755 "$$src" "$$dir/$(LAUNCHER)" && echo "shortcut: $$dir/$(LAUNCHER)"

test:
	go vet ./...
	go test ./...

clean:
	rm -f wrapi
