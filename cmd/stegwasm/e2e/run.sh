#!/bin/sh
# Browser tests of the web app and the Chrome extension (make web-test).
# Needs Python 3 with Pillow and Playwright (`pip install playwright pillow`,
# `playwright install chromium`) and ssh-keygen. Fixtures (throwaway SSH keys,
# a cover image, a CLI-made stego image) go to a temporary directory; nothing
# reads ~/.ssh.
set -eu
root=$(cd "$(dirname "$0")/../../.." && pwd)
e2e="$root/cmd/stegwasm/e2e"
tmp=$(mktemp -d)
trap 'rm -r -- "$tmp"' EXIT

ssh-keygen -q -t ed25519 -N "" -C alice -f "$tmp/alice"
ssh-keygen -q -t ed25519 -N "bobpp" -C bob -f "$tmp/bob"
python3 - "$tmp/cover.png" <<'PY'
import random, sys
from PIL import Image
random.seed(1)
im = Image.new('RGB', (400, 300))
im.putdata([(random.randrange(256), random.randrange(256), random.randrange(256)) for _ in range(400 * 300)])
im.save(sys.argv[1])
PY
printf 'hecho con el CLI' > "$tmp/cli.txt"
(cd "$root" && go run ./cmd/steg encode -i "$tmp/cover.png" -f "$tmp/cli.txt" -p clipw -o "$tmp/cli.png" --deniable)

python3 "$e2e/web_test.py" "$root/dist/web" "$tmp"
python3 "$e2e/extension_test.py" "$root/dist/extension" "$tmp"

# The extension again, with 127.0.0.1 granted up front (the permission prompt
# cannot be clicked from Playwright).
mkdir "$tmp/ext-granted"
cp "$root"/dist/extension/* "$tmp/ext-granted/"
python3 - "$tmp/ext-granted/manifest.json" <<'PY'
import json, sys
m = json.load(open(sys.argv[1]))
m['host_permissions'] = ['http://127.0.0.1/*']
json.dump(m, open(sys.argv[1], 'w'), indent=2)
PY
GRANTED=1 python3 "$e2e/extension_test.py" "$tmp/ext-granted" "$tmp"
