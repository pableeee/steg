//go:build js && wasm

// Command stegwasm exposes package stegweb to JavaScript as a global object,
// stegwasm, with three synchronous functions: capacity, encode and decode.
// Each takes one plain object and returns one: on success {ok: true, ...},
// on failure {ok: false, error: "message", code: "passphrase" | "notfound" | ""}.
// Byte fields accept a Uint8Array or a string (taken as UTF-8); passwords are
// strings. Run it in a Web Worker: Argon2id takes a second or more and Go's
// WebAssembly port has one thread.
//
// Build: GOOS=js GOARCH=wasm go build -o steg.wasm ./cmd/stegwasm
// (see `make web`).
package main

import (
	"errors"
	"fmt"
	"syscall/js"

	"github.com/pableeee/steg/stegweb"
)

func main() {
	api := js.Global().Get("Object").New()
	api.Set("capacity", js.FuncOf(wrap(capacity)))
	api.Set("encode", js.FuncOf(wrap(encode)))
	api.Set("decode", js.FuncOf(wrap(decode)))
	js.Global().Set("stegwasm", api)
	if ready := js.Global().Get("stegwasmReady"); ready.Type() == js.TypeFunction {
		ready.Invoke()
	}
	select {}
}

// wrap turns a handler into a js.Func body: one object argument in, one
// object out, with panics and errors reported as {ok: false}.
func wrap(h func(js.Value) (map[string]any, error)) func(js.Value, []js.Value) any {
	return func(_ js.Value, args []js.Value) (out any) {
		defer func() {
			if r := recover(); r != nil {
				out = failure(fmt.Errorf("internal error: %v", r))
			}
		}()
		if len(args) != 1 || args[0].Type() != js.TypeObject {
			return failure(errors.New("expected one object argument"))
		}
		res, err := h(args[0])
		if err != nil {
			return failure(err)
		}
		res["ok"] = true
		return js.ValueOf(res)
	}
}

func failure(err error) js.Value {
	code := ""
	switch {
	case errors.Is(err, stegweb.ErrPassphraseNeeded):
		code = "passphrase"
	case errors.Is(err, stegweb.ErrNothingFound):
		code = "notfound"
	}
	return js.ValueOf(map[string]any{"ok": false, "error": err.Error(), "code": code})
}

// bytesOf reads a Uint8Array or string field; missing, null and undefined
// give nil.
func bytesOf(o js.Value, name string) []byte {
	v := o.Get(name)
	switch v.Type() {
	case js.TypeUndefined, js.TypeNull:
		return nil
	case js.TypeString:
		return []byte(v.String())
	}
	b := make([]byte, v.Get("length").Int())
	js.CopyBytesToGo(b, v)
	return b
}

func boolOf(o js.Value, name string) bool {
	v := o.Get(name)
	return v.Type() == js.TypeBoolean && v.Bool()
}

func intOf(o js.Value, name string) int {
	v := o.Get(name)
	if v.Type() != js.TypeNumber {
		return 0
	}
	return v.Int()
}

func settingsOf(o js.Value) stegweb.Settings {
	return stegweb.Settings{BitsPerChannel: intOf(o, "bitsPerChannel"), Channels: intOf(o, "channels")}
}

func toJS(b []byte) js.Value {
	a := js.Global().Get("Uint8Array").New(len(b))
	js.CopyBytesToJS(a, b)
	return a
}

func capacity(o js.Value) (map[string]any, error) {
	c, err := stegweb.ImageCapacity(bytesOf(o, "image"), settingsOf(o))
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"width": c.Width, "height": c.Height,
		"full": c.Full, "deniable": c.Deniable,
		"fullAuth": c.FullAuth, "deniableAuth": c.DeniableAuth,
	}, nil
}

func encode(o js.Value) (map[string]any, error) {
	png, err := stegweb.Encode(stegweb.EncodeRequest{
		Carrier:        bytesOf(o, "carrier"),
		Payload:        bytesOf(o, "payload"),
		Password:       bytesOf(o, "password"),
		Deniable:       boolOf(o, "deniable"),
		HasDecoy:       boolOf(o, "hasDecoy"),
		Decoy:          bytesOf(o, "decoy"),
		DecoyPassword:  bytesOf(o, "decoyPassword"),
		AuthKey:        bytesOf(o, "authKey"),
		AuthPassphrase: bytesOf(o, "authPassphrase"),
		Recipient:      bytesOf(o, "recipient"),
		Settings:       settingsOf(o),
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"png": toJS(png)}, nil
}

func decode(o js.Value) (map[string]any, error) {
	r, err := stegweb.Decode(stegweb.DecodeRequest{
		Image:          bytesOf(o, "image"),
		Password:       bytesOf(o, "password"),
		AuthKey:        bytesOf(o, "authKey"),
		AuthPassphrase: bytesOf(o, "authPassphrase"),
		Senders:        bytesOf(o, "senders"),
		Settings:       settingsOf(o),
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"payload":     toJS(r.Payload),
		"checked":     r.Checked,
		"verified":    r.Verified,
		"fingerprint": r.Fingerprint,
		"comment":     r.Comment,
	}, nil
}
