"""End-to-end test of the steg web app in headless Chromium.

Usage: python3 web_test.py DIST_WEB_DIR FIXTURES_DIR (run.sh makes the fixtures)
Serves DIST_WEB_DIR on localhost, then: encode (plain, decoy, signed),
download the PNG, decode it back, wrong password, unverified sender.
"""
import functools
import http.server
import os
import sys
import threading

from playwright.sync_api import sync_playwright

web, d = sys.argv[1], sys.argv[2]


class Handler(http.server.SimpleHTTPRequestHandler):
    extensions_map = {**http.server.SimpleHTTPRequestHandler.extensions_map, '.wasm': 'application/wasm'}

    def log_message(self, *a):
        pass


srv = http.server.ThreadingHTTPServer(('127.0.0.1', 0), functools.partial(Handler, directory=web))
threading.Thread(target=srv.serve_forever, daemon=True).start()
url = f'http://127.0.0.1:{srv.server_address[1]}/index.html'

alice_pub = open(os.path.join(d, 'alice.pub')).read()
bob_pub = open(os.path.join(d, 'bob.pub')).read()
fails = []


def check(cond, what):
    print(('ok   ' if cond else 'FAIL ') + what)
    if not cond:
        fails.append(what)


with sync_playwright() as p:
    b = p.chromium.launch()
    page = b.new_page(accept_downloads=True, bypass_csp=True)
    errors = []
    page.on('console', lambda m: m.type == 'error' and errors.append(m.text))
    page.on('pageerror', lambda e: errors.append(str(e)))
    page.goto(url)

    def encode(name, msg, pw, setup=None):
        page.click('#tab-encode')
        page.set_input_files('#enc-image', os.path.join(d, 'cover.png'))
        page.wait_for_function("!document.getElementById('enc-cap').hidden")
        page.fill('#enc-msg .mk-text', msg)
        page.fill('#enc-pass', pw)
        page.fill('#enc-pass2', pw)
        if setup:
            setup()
        page.click('#enc-go')
        page.wait_for_function("!document.getElementById('enc-result').hidden || document.getElementById('enc-status').classList.contains('error')", timeout=60000)
        if not page.is_visible('#enc-result'):
            return None, page.text_content('#enc-status')
        with page.expect_download() as dl:
            page.click('#enc-save')
        out = os.path.join(d, name + '.png')
        dl.value.save_as(out)
        return out, page.text_content('#enc-cap')

    def decode(img, pw, setup=None):
        page.click('#tab-decode')
        page.set_input_files('#dec-image', img)
        page.fill('#dec-pass', pw)
        if setup:
            setup()
        page.click('#dec-go')
        page.wait_for_function("!document.getElementById('dec-result').hidden || document.getElementById('dec-status').classList.contains('error')", timeout=60000)
        if not page.is_visible('#dec-result'):
            return None, None, page.text_content('#dec-status')
        auth = page.text_content('#dec-auth') if page.is_visible('#dec-auth') else ''
        return page.text_content('#dec-text'), auth, ''

    # Plain.
    out, cap = encode('plain', 'hola, mensaje simple', 'pw1')
    check(out is not None, 'plain encode (' + (cap or '') + ')')
    txt, _, err = decode(out, 'pw1')
    check(txt == 'hola, mensaje simple', 'plain decode: %r %s' % (txt, err))
    txt, _, err = decode(out, 'nope')
    check(txt is None and 'nothing found' in err.lower(), 'wrong password: ' + err)

    # Decoy.
    def decoy():
        page.evaluate("document.querySelectorAll('details').forEach(d => d.open = true)")
        page.check('#enc-hasdecoy')
        page.fill('#enc-decoymsg .mk-text', 'lista del super: huevos, leche, pan, cafe')
        page.fill('#enc-dpass', 'dpw')
        page.fill('#enc-dpass2', 'dpw')
    out, cap = encode('decoy', 'el secreto', 'pw2', decoy)
    check(out is not None, 'decoy encode (' + (cap or '') + ')')
    txt, _, err = decode(out, 'pw2')
    check(txt == 'el secreto', 'hidden decode: %r %s' % (txt, err))
    txt, _, err = decode(out, 'dpw')
    check(txt == 'lista del super: huevos, leche, pan, cafe', 'decoy decode: %r %s' % (txt, err))
    page.reload()

    # Decoy smaller than the message: rejected before Argon2id.
    def small_decoy():
        page.evaluate("document.querySelectorAll('details').forEach(d => d.open = true)")
        page.check('#enc-hasdecoy')
        page.fill('#enc-decoymsg .mk-text', 'x')
        page.fill('#enc-dpass', 'dpw')
        page.fill('#enc-dpass2', 'dpw')
    out, err = encode('bad', 'y' * 200, 'pw', small_decoy)
    check(out is None and 'decoy' in err, 'small decoy rejected: ' + (err or ''))
    page.reload()

    # Signed by alice for bob (bob's key is encrypted).
    def sign():
        page.evaluate("document.querySelectorAll('details').forEach(d => d.open = true)")
        page.set_input_files('#enc-key', os.path.join(d, 'alice'))
        page.check('#enc-recipient input[value=paste]')
        page.fill('#enc-recipient .ks-paste', bob_pub)
    out, cap = encode('signed', 'firmado por alice', 'pw3', sign)
    check(out is not None, 'signed encode: ' + (cap or ''))

    def verify(pp, senders):
        def f():
            page.evaluate("document.querySelectorAll('details').forEach(d => d.open = true)")
            page.set_input_files('#dec-key', os.path.join(d, 'bob'))
            page.check('#dec-senders input[value=paste]')
            page.fill('#dec-senders .ks-paste', senders)
            if pp:
                page.fill('#dec-key-pp', pp)
        return f
    txt, auth, err = decode(out, 'pw3', verify(None, alice_pub))
    check(txt is None and 'passphrase' in err and page.is_visible('#dec-key-pp'), 'asks for passphrase: ' + err)
    page.fill('#dec-key-pp', 'bobpp')
    page.click('#dec-go')
    page.wait_for_function("!document.getElementById('dec-result').hidden || document.getElementById('dec-status').classList.contains('error')", timeout=60000)
    auth = page.text_content('#dec-auth')
    check(page.text_content('#dec-text') == 'firmado por alice' and auth.startswith('✓') and 'alice' in auth, 'verified: ' + auth)
    page.reload()
    txt, auth, err = decode(out, 'pw3', verify(None, bob_pub))
    page.fill('#dec-key-pp', 'bobpp')
    page.click('#dec-go')
    page.wait_for_function("!document.getElementById('dec-result').hidden || document.getElementById('dec-status').classList.contains('error')", timeout=60000)
    auth = page.text_content('#dec-auth')
    check(page.text_content('#dec-text') == 'firmado por alice' and auth.startswith('✗'), 'wrong sender is unverified: ' + auth)

    # A JPEG is refused with a clear message.
    page.reload()
    from PIL import Image
    Image.open(os.path.join(d, 'cover.png')).save(os.path.join(d, 'cover.jpg'), quality=90)
    txt, _, err = decode(os.path.join(d, 'cover.jpg'), 'pw')
    check(txt is None and 'JPEG' in err and err[0].isupper(), 'jpeg refused: ' + err)

    check(not errors, 'no console errors: %s' % errors)
    b.close()

srv.shutdown()
print('FAILED: %d' % len(fails) if fails else 'ALL OK')
sys.exit(1 if fails else 0)
