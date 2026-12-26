#!/bin/sh
set -eu

cd "$(dirname "$0")/.."
if [ "$(uname -s)-$(uname -m)" != Darwin-arm64 ]; then
    echo 'Packaging requires an Apple silicon Mac.' >&2
    exit 1
fi

name=MindWeaver-macOS-arm64
mkdir -p dist
stage=$(mktemp -d "dist/.mac-package.XXXXXX")
trap 'rm -rf -- "$stage"' EXIT HUP INT TERM
bundle="$stage/$name"
mkdir "$bundle"

# Build into an empty directory. Never copy a developer's .build or live data.
GOOS=darwin GOARCH=arm64 "${MW_GO:-go}" build -o "$bundle/" ./cmd/mindweaver ./cmd/mindweaver-pdf
for binary in "$bundle/mindweaver" "$bundle/mindweaver-pdf"; do
    test "$(/usr/bin/lipo -archs "$binary")" = arm64
    /usr/bin/codesign --verify --strict "$binary"
done
"$bundle/mindweaver" version
"$bundle/mindweaver-pdf" -probe
install -m 755 packaging/macos/MindWeaver.command "$bundle/"
cp packaging/macos/README.txt qualification/supplychain/testdata/release-documents/NOTICE.txt "$bundle/"
(
    cd "$bundle"
    /usr/bin/shasum -a 256 mindweaver mindweaver-pdf MindWeaver.command README.txt NOTICE.txt > SHA256SUMS
    cd ..
    /usr/bin/zip -Xq "$name.zip" "$name/"*
    /usr/bin/unzip -qt "$name.zip"
)
mv -f "$stage/$name.zip" "dist/$name.zip"
printf 'Created %s/dist/%s.zip\n' "$PWD" "$name"
