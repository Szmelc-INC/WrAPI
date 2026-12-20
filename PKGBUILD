# Maintainer: silverx <silverx@localhost>
# Arch package for WrAPI. Builds from the GitHub repo with the vendored
# Go modules (no network needed beyond the source fetch).

pkgname=wrapi
pkgver=0.17.0
pkgrel=1
pkgdesc='Wrapper API for web AI chats (Google AI Mode, ChatGPT, Brave, Lumo, Mercury, Ecosia and more; Meta AI): OpenAI-compatible localhost daemon, windowless browser, sandboxed agent harness, operation chains, MCP server, free-cloud catalog and account-free tunnels'
arch=('x86_64')
url='https://github.com/Szmelc-INC/WrAPI'
license=('MIT')
depends=('glibc')
makedepends=('git' 'go')
optdepends=(
  'bubblewrap: lets wrapi agent run commands, sandboxed'
  'xorg-server-xvfb: virtual mode, a browser without any window (recommended)'
  'hyprland: window placement on a dedicated workspace (sway and i3 work too)'
  'xorg-xwayland: control of the browser window on Plasma and GNOME Wayland sessions'
  'openssh: wrapi cloud tunnel through Pinggy, no account'
  'cloudflared: wrapi cloud tunnel through TryCloudflare, no account'
  'poppler: read PDFs with -f, wrapi digest and the agent'
  'pandoc: read .docx, .odt, .epub, .rtf, .pptx and .xlsx files'
)
source=("$pkgname::git+$url.git#branch=main")
sha256sums=('SKIP')

pkgver() {
  cd "$pkgname"
  # No tags yet: version as revisions-since-import.
  printf "0.17.0.r%s.%s" "$(git rev-list --count HEAD)" "$(git rev-parse --short HEAD)"
}

prepare() {
  cd "$pkgname"
  # Vendored in-repo; keep go.sum honest.
  go mod verify
}

build() {
  cd "$pkgname"
  export CGO_ENABLED=0
  go build -trimpath -mod=vendor -ldflags="-s -w -X main.version=$pkgver" -o wrapi ./cmd/wrapi
}

check() {
  cd "$pkgname"
  go vet ./...
  go test ./...
}

package() {
  cd "$pkgname"

  install -Dm755 wrapi "$pkgdir/usr/bin/wrapi"
  install -Dm644 LICENSE "$pkgdir/usr/share/licenses/$pkgname/LICENSE"
  install -Dm644 README.md "$pkgdir/usr/share/doc/$pkgname/README.md"
  install -Dm644 INSTALL-AGENT.md "$pkgdir/usr/share/doc/$pkgname/INSTALL-AGENT.md"

  # Site drivers: JSON specs, tunable without rebuilding.
  install -dm755 "$pkgdir/usr/share/wrapi/drivers"
  install -Dm644 drivers/*.json "$pkgdir/usr/share/wrapi/drivers/"

  # Plugin for Claude Code with the chain templates.
  install -dm755 "$pkgdir/usr/share/wrapi/plugin"
  cp -r --no-preserve=ownership plugin/. "$pkgdir/usr/share/wrapi/plugin/"
  rm "$pkgdir/usr/share/wrapi/plugin/embed.go"

  install -Dm644 packaging/wrapi.service "$pkgdir/usr/lib/systemd/user/wrapi.service"

  ./wrapi completion bash | install -Dm644 /dev/stdin "$pkgdir/usr/share/bash-completion/completions/wrapi"
  ./wrapi completion zsh | install -Dm644 /dev/stdin "$pkgdir/usr/share/zsh/site-functions/_wrapi"
  ./wrapi completion fish | install -Dm644 /dev/stdin "$pkgdir/usr/share/fish/vendor_completions.d/wrapi.fish"
}
