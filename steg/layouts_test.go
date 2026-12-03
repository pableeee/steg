package steg_test

import (
	"image/draw"
	"io"

	"github.com/pableeee/steg/steg"
)

type singleEncodeFn func(m draw.Image, pass []byte, r io.Reader, bitsPerChannel, channels int) error

// singleLayouts lists the single-payload encoders of both singleLayouts, sequential and
// parallel: the full layout (the default) and the grouped one (--deniable).
// Tests of carrier handling run over all of them, because the two singleLayouts
// reach the pixels through different orders and writers.
var singleLayouts = []struct {
	name           string
	encode, encPar singleEncodeFn
}{
	{"full", steg.Encode, steg.EncodeParallel},
	{"grouped", steg.EncodeDeniable, steg.EncodeDeniableParallel},
}
