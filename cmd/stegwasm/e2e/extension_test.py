"""Loads the unpacked extension in Chromium and checks:
- the service worker starts and the app page opens from the extension;
- a CLI-made image decodes in the extension page;
- ?src= with a data: URL decodes directly; with an http URL the page offers
  the permission button (granting it needs a user click in a real browser).
Usage: python3 extension_test.py DIST_EXTENSION_DIR FIXTURES_DIR (run.sh makes the fixtures)
"""
import base64
import functools
import http.server
import os
import sys
import tempfile
import threading
import urllib.parse

from playwright.sync_api import sync_playwright

ext, d = sys.argv[1], sys.argv[2]
fails = []


def check(cond, what):
    print(('ok   ' if cond else 'FAIL ') + what)
    if not cond:
        fails.append(what)


class H(http.server.SimpleHTTPRequestHandler):
    def log_message(self, *a):
        pass


srv = http.server.ThreadingHTTPServer(('127.0.0.1', 0), functools.partial(H, directory=d))
threading.Thread(target=srv.serve_forever, daemon=True).start()
img_url = f'http://127.0.0.1:{srv.server_address[1]}/cli.png'

with sync_playwright() as p, tempfile.TemporaryDirectory() as prof:
    ctx = p.chromium.launch_persistent_context(prof, channel='chromium', headless=True, args=[
        f'--disable-extensions-except={ext}', f'--load-extension={ext}'])
    sw = ctx.service_workers[0] if ctx.service_workers else ctx.wait_for_event('serviceworker', timeout=15000)
    ext_id = sw.url.split('/')[2]
    check(bool(ext_id), 'service worker running, extension id ' + ext_id)
    base = f'chrome-extension://{ext_id}/index.html'
    page = ctx.new_page()
    errors = []
    page.on('pageerror', lambda e: errors.append(str(e)))
    page.on('console', lambda m: m.type == 'error' and errors.append(m.text))

    def read(pw):
        page.fill('#dec-pass', pw)
        page.click('#dec-go')
        page.wait_for_selector('#dec-result:not([hidden]), #dec-status.error', timeout=60000)
        return page.text_content('#dec-text') if page.is_visible('#dec-result') else 'ERR ' + page.text_content('#dec-status')

    page.goto(base)
    page.set_input_files('#dec-image', os.path.join(d, 'cli.png'))
    check(read('clipw') == 'hecho con el CLI', 'CLI image decodes in the extension')

    data = 'data:image/png;base64,' + base64.b64encode(open(os.path.join(d, 'cli.png'), 'rb').read()).decode()
    page.goto(base + '?src=' + urllib.parse.quote(data, safe=''))
    page.wait_for_selector('#dec-preview:not([hidden])', timeout=15000)
    check(read('clipw') == 'hecho con el CLI', 'data: URL from ?src= decodes')

    page.goto(base + '?src=' + urllib.parse.quote(img_url, safe=''))
    page.wait_for_selector('#dec-grant:not([hidden]), #dec-preview:not([hidden])', timeout=15000)
    grant = page.is_visible('#dec-grant')
    if os.environ.get('GRANTED'):
        check(not grant and read('clipw') == 'hecho con el CLI', 'granted site: image downloaded and decoded')
    else:
        check(grant, 'http image without permission offers: ' + (page.text_content('#dec-grant') if grant else 'loaded directly'))

    check(all('CORS policy' in e or 'net::ERR_FAILED' in e for e in errors), 'no unexpected errors: %s' % errors)
    ctx.close()

srv.shutdown()
print('FAILED: %d' % len(fails) if fails else 'ALL OK')
sys.exit(1 if fails else 0)
