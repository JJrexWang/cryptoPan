#!/usr/bin/env bash
# Build cryptoPan fpk package.
#
# Usage:
#   bash scripts/build_fpk.sh           # build with default fnpack
#   bash scripts/build_fpk.sh --clean   # clean before build
#
# Output:
#   fpk/cryptopan.fpk   # ready for appcenter-cli install-fpk
#
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")/.." && pwd)"
cd "$SCRIPT_DIR"

# Find Go binary (try common locations)
GO_BIN=""
for candidate in \
    "$(command -v go 2>/dev/null)" \
    "$HOME/go/bin/go" \
    "$HOME/.local/go/bin/go" \
    "/usr/local/go/bin/go" \
    "/usr/lib/go/bin/go"; do
    if [[ -x "$candidate" ]]; then
        GO_BIN="$candidate"
        break
    fi
done
if [[ -z "$GO_BIN" ]]; then
    echo "❌ go not found. Install Go 1.23+ or set PATH."
    echo "   (Try: export PATH=\$PATH:\$HOME/go/bin)"
    exit 1
fi

# Find fnpack
FNPACK="${FNPACK:-$(command -v fnpack || true)}"
if [[ -z "$FNPACK" ]]; then
    echo "❌ fnpack not found. Install:"
    echo "   curl -sSLo /usr/local/bin/fnpack https://static2.fnnas.com/fnpack/fnpack-1.2.1-linux-amd64"
    echo "   chmod +x /usr/local/bin/fnpack"
    exit 1
fi

# Optional clean
if [[ "${1:-}" == "--clean" ]]; then
    echo "🧹 cleaning..."
    rm -f cryptopan fpk/cryptopan.fpk fpk/app/bin/cryptopan
fi

echo "🔨 building cryptopan binary (using $GO_BIN)..."
"$GO_BIN" build -o cryptopan ./cmd/cryptopan
if [[ ! -x cryptopan ]]; then
    echo "❌ build failed"
    exit 1
fi
echo "   ✓ $(ls -la cryptopan | awk '{print $5}') bytes"

echo "📦 copying binary to fpk/app/bin/"
mkdir -p fpk/app/bin
cp cryptopan fpk/app/bin/cryptopan
chmod +x fpk/app/bin/cryptopan

echo "📦 building fpk with fnpack..."
cd fpk
"$FNPACK" build

if [[ ! -f cryptopan.fpk ]]; then
    echo "❌ fpk build failed"
    exit 1
fi

echo ""
echo "✅ done!"
echo "   fpk file: $(realpath cryptopan.fpk)"
echo "   size:     $(du -h cryptopan.fpk | awk '{print $1}')"
echo ""
echo "📋 next steps:"
echo "   1. (Optional) inspect fpk contents:"
echo "      mkdir /tmp/inspect && cd /tmp/inspect"
echo "      cp $SCRIPT_DIR/fpk/cryptopan.fpk ./pkg.gz && gunzip pkg.gz && tar -xf pkg"
echo ""
echo "   2. Transfer to fnOS:"
echo "      scp cryptopan.fpk jjrex@<fnos-ip>:/tmp/"
echo ""
echo "   3. Install on fnOS:"
echo "      ssh jjrex@<fnos-ip> 'appcenter-cli install-fpk /tmp/cryptopan.fpk'"
echo ""
echo "   Or for dev iteration on fnOS:"
echo "      ssh jjrex@<fnos-ip> 'cd /path/to/fpk && appcenter-cli install-local'"