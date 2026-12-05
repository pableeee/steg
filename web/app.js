// UI of the steg web app and Chrome extension. All steg work happens in
// worker.js (steg.wasm, the Go package stegweb); this file only gathers
// inputs and shows results. Images go to the worker as file bytes, never via
// a canvas, so the browser cannot colour-manage away the hidden bits.
'use strict';

const $ = (id) => document.getElementById(id);
const inExtension = typeof chrome !== 'undefined' && !!(chrome.runtime && chrome.runtime.id);

// ---- worker ---------------------------------------------------------------

const worker = new Worker('worker.js');
let nextId = 0;
const pending = new Map();
worker.onmessage = (e) => {
  const p = pending.get(e.data.id);
  pending.delete(e.data.id);
  if (p) p(e.data.result);
};
function call(op, args) {
  return new Promise((resolve) => {
    const id = nextId++;
    pending.set(id, resolve);
    worker.postMessage({ id, op, args });
  });
}

// ---- helpers --------------------------------------------------------------

function fmtBytes(n) {
  if (n < 1024) return n + ' bytes';
  if (n < 1024 * 1024) return (n / 1024).toFixed(n < 10240 ? 1 : 0) + ' KB';
  return (n / 1024 / 1024).toFixed(1) + ' MB';
}

function setStatus(el, text, kind) {
  text = text || '';
  el.textContent = text.charAt(0).toUpperCase() + text.slice(1);
  el.className = 'status' + (kind ? ' ' + kind : '');
}

async function readFile(input) {
  const f = input.files && input.files[0];
  return f ? new Uint8Array(await f.arrayBuffer()) : null;
}

function intVal(id, def) {
  const v = parseInt($(id).value, 10);
  return Number.isFinite(v) ? v : def;
}

function busy(button, on) {
  button.disabled = on;
  button.classList.toggle('busy', on);
}

// A message editor: Text or File radio, a textarea and a file input.
function messageField(fs) {
  const text = fs.querySelector('.mk-text');
  const file = fs.querySelector('.mk-file');
  const size = fs.querySelector('.size');
  const mode = () => fs.querySelector('input[type=radio]:checked').value;
  const update = () => {
    text.hidden = mode() !== 'text';
    file.hidden = mode() !== 'file';
    const n = mode() === 'text'
      ? new TextEncoder().encode(text.value).length
      : (file.files[0] ? file.files[0].size : 0);
    size.textContent = n ? fmtBytes(n) : '';
    fs.dispatchEvent(new Event('sizechange'));
  };
  fs.addEventListener('change', update);
  text.addEventListener('input', update);
  update();
  return {
    async bytes() {
      if (mode() === 'text') return new TextEncoder().encode(text.value);
      return readFile(file);
    },
    size() {
      return mode() === 'text' ? new TextEncoder().encode(text.value).length : (file.files[0] ? file.files[0].size : 0);
    },
  };
}

// A public key source: a GitHub user or pasted authorized_keys lines.
function keySource(fs) {
  const gh = fs.querySelector('.ks-github');
  const paste = fs.querySelector('.ks-paste');
  const mode = () => fs.querySelector('input[type=radio]:checked').value;
  fs.addEventListener('change', () => {
    gh.hidden = mode() !== 'github';
    paste.hidden = mode() !== 'paste';
  });
  return {
    filled() { return mode() === 'github' ? gh.value.trim() !== '' : paste.value.trim() !== ''; },
    // authorized_keys text, or null when empty.
    async text() {
      if (mode() === 'paste') return paste.value.trim() || null;
      const user = gh.value.trim().replace(/^@/, '');
      if (!user) return null;
      if (!/^[A-Za-z0-9](?:[A-Za-z0-9]|-[A-Za-z0-9]){0,38}$/.test(user)) {
        throw new Error('"' + user + '" is not a valid GitHub username');
      }
      let res;
      try {
        res = await fetch('https://api.github.com/users/' + user + '/keys', { referrerPolicy: 'no-referrer' });
      } catch (err) {
        throw new Error('could not reach GitHub to get ' + user + "'s keys");
      }
      if (res.status === 404) throw new Error('GitHub user ' + user + ' not found');
      if (!res.ok) throw new Error('GitHub answered ' + res.status + ' for ' + user + "'s keys");
      const keys = await res.json();
      return keys.map((k) => k.key + ' github.com/' + user).join('\n');
    },
  };
}

// An SSH private key input and its passphrase field, shown on demand.
function privateKey(input) {
  const ppLabel = input.closest('details').querySelector('.pp');
  const pp = ppLabel.querySelector('input');
  input.addEventListener('change', () => { ppLabel.hidden = true; pp.value = ''; });
  return {
    has() { return input.files.length > 0; },
    bytes() { return readFile(input); },
    passphrase() { return pp.value; },
    askPassphrase() { ppLabel.hidden = false; pp.focus(); },
  };
}

// A drop zone fed by a file chooser, dropped files or a dropped/given URL.
function dropZone(zone, input, preview, label, onImage) {
  let url = null;
  const show = (bytes, name) => {
    if (url) URL.revokeObjectURL(url);
    url = URL.createObjectURL(new Blob([bytes]));
    preview.src = url;
    preview.hidden = false;
    label.textContent = name + ' · ' + fmtBytes(bytes.length) + ' · click to change';
    onImage(bytes, name);
  };
  zone.addEventListener('click', () => input.click());
  zone.addEventListener('keydown', (e) => { if (e.key === 'Enter' || e.key === ' ') { e.preventDefault(); input.click(); } });
  input.addEventListener('change', async () => {
    const f = input.files[0];
    if (f) show(new Uint8Array(await f.arrayBuffer()), f.name);
  });
  zone.addEventListener('dragover', (e) => { e.preventDefault(); zone.classList.add('over'); });
  zone.addEventListener('dragleave', () => zone.classList.remove('over'));
  zone.addEventListener('drop', async (e) => {
    e.preventDefault();
    zone.classList.remove('over');
    const f = e.dataTransfer.files[0];
    if (f) { show(new Uint8Array(await f.arrayBuffer()), f.name); return; }
    const uri = (e.dataTransfer.getData('text/uri-list') || '').split('\n')[0].trim();
    if (uri) zone.dispatchEvent(new CustomEvent('url', { detail: uri }));
  });
  return { show };
}

function nameFromURL(u) {
  try {
    const p = new URL(u).pathname.split('/').pop();
    return decodeURIComponent(p) || 'image';
  } catch { return 'image'; }
}

// Fetches an image URL as bytes. In the extension, a site the user has not
// granted yet fails, and the caller offers a button to grant it.
async function fetchImage(u) {
  const res = await fetch(u, { credentials: 'omit', referrerPolicy: 'no-referrer' });
  if (!res.ok) throw new Error('the site answered ' + res.status);
  return new Uint8Array(await res.arrayBuffer());
}

function isText(bytes) {
  let s;
  try { s = new TextDecoder('utf-8', { fatal: true }).decode(bytes); } catch { return null; }
  // Control characters other than tab, newline and CR mean binary data.
  return /[\u0000-\u0008\u000b\u000c\u000e-\u001f\u007f]/.test(s) ? null : s;
}

// ---- tabs -----------------------------------------------------------------

function selectTab(which) {
  for (const t of ['decode', 'encode']) {
    $('tab-' + t).setAttribute('aria-selected', String(t === which));
    $('panel-' + t).hidden = t !== which;
  }
}
$('tab-decode').addEventListener('click', () => selectTab('decode'));
$('tab-encode').addEventListener('click', () => selectTab('encode'));

// ---- decode ---------------------------------------------------------------

let decImage = null;
let decURL = null;
const decKey = privateKey($('dec-key'));
const decSenders = keySource($('dec-senders'));
const decDrop = dropZone($('dec-drop'), $('dec-image'), $('dec-preview'), $('dec-drop-text'), (bytes) => {
  decImage = bytes;
  $('dec-result').hidden = true;
  setStatus($('dec-status'), '');
});

async function loadDecodeURL(u) {
  const status = $('dec-status');
  const grant = $('dec-grant');
  grant.hidden = true;
  let origin = '';
  try { origin = new URL(u).origin; } catch { /* data: or invalid */ }
  $('dec-src').hidden = false;
  $('dec-src').textContent = 'Image from ' + (origin && origin !== 'null' ? origin : 'the page');
  if (u.startsWith('blob:')) {
    setStatus(status, 'This image only exists inside its page. Save it from there and drop the file here.', 'error');
    return;
  }
  setStatus(status, 'Downloading the image…');
  try {
    const bytes = await fetchImage(u);
    decDrop.show(bytes, nameFromURL(u));
    setStatus(status, '');
    $('dec-pass').focus();
  } catch (err) {
    if (inExtension && origin.startsWith('http')) {
      setStatus(status, 'steg needs your permission to read images from ' + origin + '.', 'error');
      grant.textContent = 'Allow reading images from ' + new URL(u).hostname;
      grant.hidden = false;
      grant.onclick = async () => {
        // Match patterns take no port: the grant covers the host on any port.
        const { protocol, hostname } = new URL(u);
        const ok = await chrome.permissions.request({ origins: [protocol + '//' + hostname + '/*'] });
        if (ok) loadDecodeURL(u);
      };
    } else {
      setStatus(status, 'Could not download the image (' + err.message + '). Save it and drop the file here.', 'error');
    }
  }
}
$('dec-drop').addEventListener('url', (e) => loadDecodeURL(e.detail));

$('dec-go').addEventListener('click', async () => {
  const status = $('dec-status');
  const btn = $('dec-go');
  $('dec-result').hidden = true;
  if (!decImage) { setStatus(status, 'Choose an image first.', 'error'); return; }
  const password = $('dec-pass').value;
  if (!password) { setStatus(status, 'Enter the password.', 'error'); $('dec-pass').focus(); return; }

  const args = { image: decImage, password, bitsPerChannel: intVal('dec-bpc', 1), channels: intVal('dec-ch', 3) };
  busy(btn, true);
  try {
    if (decKey.has() || decSenders.filled()) {
      if (!decKey.has() || !decSenders.filled()) {
        throw new Error('To check the sender, give both your SSH private key and the senders\' keys (or clear both).');
      }
      setStatus(status, 'Getting the senders\' keys…');
      args.senders = await decSenders.text();
      args.authKey = await decKey.bytes();
      args.authPassphrase = decKey.passphrase();
    }
    setStatus(status, 'Deriving the key from the password… (this is slow on purpose)');
    const r = await call('decode', args);
    if (!r.ok) {
      if (r.code === 'passphrase') decKey.askPassphrase();
      throw new Error(r.error);
    }
    setStatus(status, '');
    showDecoded(r);
  } catch (err) {
    setStatus(status, err.message, 'error');
  } finally {
    busy(btn, false);
  }
});

function showDecoded(r) {
  const auth = $('dec-auth');
  auth.hidden = !r.checked;
  if (r.checked) {
    auth.className = 'auth ' + (r.verified ? 'ok' : 'bad');
    auth.textContent = r.verified
      ? '✓ Signed by ' + (r.comment || 'a listed sender') + ' (' + r.fingerprint + ')'
      : '✗ Not signed by any of the listed senders. Anyone with the password could have written this.';
  }
  const text = isText(r.payload);
  $('dec-text').hidden = text === null;
  $('dec-copy').hidden = text === null;
  $('dec-bin').hidden = text !== null;
  if (text !== null) {
    $('dec-text').textContent = text;
    $('dec-copy').onclick = () => navigator.clipboard.writeText(text);
  } else {
    $('dec-bin').textContent = 'The message is a file (' + fmtBytes(r.payload.length) + '), not text.';
  }
  if (decURL) URL.revokeObjectURL(decURL);
  decURL = URL.createObjectURL(new Blob([r.payload]));
  const save = $('dec-save');
  save.href = decURL;
  save.download = text !== null ? 'message.txt' : 'message.bin';
  $('dec-result').hidden = false;
}

// ---- encode ---------------------------------------------------------------

let encImage = null;
let encName = 'image';
let encCap = null;
let encURL = null;
const encMsg = messageField($('enc-msg'));
const encDecoy = messageField($('enc-decoymsg'));
const encKey = privateKey($('enc-key'));
const encRecipient = keySource($('enc-recipient'));

const encDrop = dropZone($('enc-drop'), $('enc-image'), $('enc-preview'), $('enc-drop-text'), (bytes, name) => {
  encImage = bytes;
  encName = name.replace(/\.[^.]*$/, '') || 'image';
  $('enc-result').hidden = true;
  refreshCapacity();
});
$('enc-drop').addEventListener('url', async (e) => {
  try {
    encDrop.show(await fetchImage(e.detail), nameFromURL(e.detail));
  } catch (err) {
    setStatus($('enc-status'), 'Could not download that image. Save it and drop the file here.', 'error');
  }
});

async function refreshCapacity() {
  const el = $('enc-cap');
  if (!encImage) return;
  const r = await call('capacity', { image: encImage, bitsPerChannel: intVal('enc-bpc', 1), channels: intVal('enc-ch', 3) });
  if (!r.ok) {
    encCap = null;
    el.hidden = false;
    el.textContent = r.error;
    el.className = 'hint error';
    return;
  }
  encCap = r;
  updateFit();
}

function updateFit() {
  const el = $('enc-cap');
  if (!encCap) return;
  const deniable = $('enc-deniable').checked || $('enc-hasdecoy').checked;
  const signed = encKey.has();
  const cap = deniable ? (signed ? encCap.deniableAuth : encCap.deniable) : (signed ? encCap.fullAuth : encCap.full);
  const n = encMsg.size();
  el.hidden = false;
  el.className = 'hint' + (n > cap ? ' error' : '');
  el.textContent = encCap.width + '×' + encCap.height + ' · fits ' + fmtBytes(cap) +
    (deniable ? ' per message in deniable mode' : '') +
    (n ? ' · message ' + fmtBytes(n) + (n > cap ? ', too large' : '') : '');
}

for (const id of ['enc-bpc', 'enc-ch']) $(id).addEventListener('change', refreshCapacity);
$('enc-msg').addEventListener('sizechange', updateFit);
$('enc-key').addEventListener('change', updateFit);
$('enc-deniable').addEventListener('change', updateFit);
$('enc-hasdecoy').addEventListener('change', () => {
  const on = $('enc-hasdecoy').checked;
  $('enc-decoy').hidden = !on;
  if (on) $('enc-deniable').checked = true;
  $('enc-deniable').disabled = on;
  updateFit();
});

$('enc-go').addEventListener('click', async () => {
  const status = $('enc-status');
  const btn = $('enc-go');
  $('enc-result').hidden = true;
  try {
    if (!encImage) throw new Error('Choose a cover image first.');
    const payload = await encMsg.bytes();
    if (!payload || payload.length === 0) throw new Error('Write a message or choose a file.');
    const password = $('enc-pass').value;
    if (!password) throw new Error('Choose a password.');
    if (password !== $('enc-pass2').value) throw new Error('The two passwords do not match.');

    const args = {
      carrier: encImage, payload, password,
      deniable: $('enc-deniable').checked,
      bitsPerChannel: intVal('enc-bpc', 1), channels: intVal('enc-ch', 3),
    };
    if ($('enc-hasdecoy').checked) {
      const decoy = await encDecoy.bytes();
      if (!decoy || decoy.length === 0) throw new Error('Write the decoy message or choose a file.');
      const dp = $('enc-dpass').value;
      if (!dp) throw new Error('Choose a password for the decoy.');
      if (dp !== $('enc-dpass2').value) throw new Error('The two decoy passwords do not match.');
      Object.assign(args, { hasDecoy: true, decoy, decoyPassword: dp });
    }
    busy(btn, true);
    if (encKey.has() || encRecipient.filled()) {
      if (!encKey.has() || !encRecipient.filled()) {
        throw new Error('To sign, give both your SSH private key and the recipient\'s key (or clear both).');
      }
      setStatus(status, 'Getting the recipient\'s key…');
      args.recipient = await encRecipient.text();
      args.authKey = await encKey.bytes();
      args.authPassphrase = encKey.passphrase();
    }
    setStatus(status, 'Hiding the message and checking the result… (this is slow on purpose)');
    const r = await call('encode', args);
    if (!r.ok) {
      if (r.code === 'passphrase') encKey.askPassphrase();
      throw new Error(r.error);
    }
    setStatus(status, '');
    if (encURL) URL.revokeObjectURL(encURL);
    encURL = URL.createObjectURL(new Blob([r.png], { type: 'image/png' }));
    const save = $('enc-save');
    save.href = encURL;
    save.download = encName + '.png';
    $('enc-result').hidden = false;
  } catch (err) {
    setStatus(status, err.message, 'error');
  } finally {
    busy(btn, false);
  }
});

// ---- start ----------------------------------------------------------------

{
  const src = new URLSearchParams(location.search).get('src');
  if (src) {
    selectTab('decode');
    loadDecodeURL(src);
  }
}
