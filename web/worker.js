// Runs steg.wasm off the main thread: Argon2id blocks for a second or more.
// Messages in: {id, op: "capacity" | "encode" | "decode", args}.
// Messages out: {id, result}, where result is what stegwasm returned, or
// {id, result: {ok: false, error}} if the module failed to load.
importScripts('wasm_exec.js');

const loaded = (async () => {
  const go = new Go();
  const ready = new Promise((resolve) => { self.stegwasmReady = resolve; });
  const res = await fetch('steg.wasm');
  const { instance } = await WebAssembly.instantiateStreaming(res, go.importObject);
  go.run(instance);
  await ready;
})();

self.onmessage = async (e) => {
  const { id, op, args } = e.data;
  let result;
  try {
    await loaded;
    result = self.stegwasm[op](args);
  } catch (err) {
    result = { ok: false, error: 'steg could not start: ' + err.message, code: '' };
  }
  const transfer = [];
  if (result.png) transfer.push(result.png.buffer);
  if (result.payload) transfer.push(result.payload.buffer);
  self.postMessage({ id, result }, transfer);
};
