#!/bin/sh
set -eu

bin=$(CDPATH= cd -P -- "$(dirname -- "$0")" && pwd -P)
data="${HOME:?}/Library/Application Support/MindWeaver"
umask 077
mkdir -p "$data"
cd -P "$data"
printf '数据目录为 %s\n按 Control+C 可以安全退出。\n' "$PWD"
exec "$bin/mindweaver" serve -no-browser
