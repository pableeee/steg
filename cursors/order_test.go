package cursors_test

import (
	"image"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/pableeee/steg/cursors"
)

func fullOrder(t *testing.T, w, h, publicLen int, key [32]byte) []uint32 {
	t.Helper()
	order, err := cursors.NewPixelOrder(w, h, publicLen)
	require.NoError(t, err)
	cursors.FinishPixelOrder(order, publicLen, key)
	return order
}

// toPoints maps pixel indices back to coordinates: index i is (i%w, i/w).
func toPoints(order []uint32, w int) []image.Point {
	out := make([]image.Point, len(order))
	for i, idx := range order {
		out[i] = image.Pt(int(idx)%w, int(idx)/w)
	}
	return out
}

// TestPixelOrderGolden pins the traversal order, which is part of the on-image
// format. If this fails, the change breaks every existing encoded image: either
// revert it or treat it as a deliberate format bump and update the vectors.
func TestPixelOrderGolden(t *testing.T) {
	var key [32]byte
	for i := range key {
		key[i] = byte(i)
	}
	// 43 = ceil(128/3): the salt prefix length at the default 3 bits/pixel.
	// The vectors are coordinates, pinned before the order was stored as
	// indices; comparing through toPoints shows the permutation is unchanged.
	points := toPoints(fullOrder(t, 64, 48, 43, key), 64)

	pts := func(xy ...int) []image.Point {
		out := make([]image.Point, 0, len(xy)/2)
		for i := 0; i < len(xy); i += 2 {
			out = append(out, image.Pt(xy[i], xy[i+1]))
		}
		return out
	}
	// Public prefix (key-independent).
	require.Equal(t, pts(40, 26, 54, 8, 59, 8, 44, 32, 45, 23, 33, 35, 11, 23, 49, 20), points[:8])
	// Last public position and first secret one.
	require.Equal(t, pts(19, 12, 62, 35), points[42:44])
	// Tail of the secret remainder.
	require.Equal(t, pts(27, 26, 16, 3, 44, 12, 50, 32, 31, 45, 11, 32, 0, 40, 32, 41), points[len(points)-8:])
}

// TestPixelOrderIsPermutation checks every pixel appears exactly once, for
// several shapes and prefix lengths including the degenerate ones.
func TestPixelOrderIsPermutation(t *testing.T) {
	for _, tc := range []struct{ w, h, k int }{
		{1, 1, 0}, {1, 1, 1}, {1, 2, 1}, {2, 1, 2}, {1, 43, 43}, {13, 1, 5},
		{7, 3, 0}, {3, 7, 21}, {64, 48, 43}, {100, 37, 128}, {37, 100, 16},
	} {
		points := toPoints(fullOrder(t, tc.w, tc.h, tc.k, [32]byte{1, 2, 3}), tc.w)
		require.Len(t, points, tc.w*tc.h)
		seen := make(map[image.Point]bool, len(points))
		for _, p := range points {
			require.True(t, p.In(image.Rect(0, 0, tc.w, tc.h)), "%dx%d: %v out of range", tc.w, tc.h, p)
			require.False(t, seen[p], "%dx%d k=%d: %v appears twice", tc.w, tc.h, tc.k, p)
			seen[p] = true
		}
	}
}

// TestPixelOrderPublicPrefix checks the first publicLen positions depend only
// on the dimensions (so a decoder can find the salt without a key) while the
// remainder depends on the key.
func TestPixelOrderPublicPrefix(t *testing.T) {
	for _, tc := range []struct{ w, h, k int }{
		{64, 48, 43}, {200, 3, 128}, {9, 9, 16},
	} {
		noKey, err := cursors.NewPixelOrder(tc.w, tc.h, tc.k)
		require.NoError(t, err)
		a := fullOrder(t, tc.w, tc.h, tc.k, [32]byte{0xaa})
		b := fullOrder(t, tc.w, tc.h, tc.k, [32]byte{0xbb})

		require.Equal(t, noKey[:tc.k], a[:tc.k])
		require.Equal(t, noKey[:tc.k], b[:tc.k])
		require.NotEqual(t, a[tc.k:], b[tc.k:])
	}
}

func TestNewPixelOrderRejectsTooFewPixels(t *testing.T) {
	_, err := cursors.NewPixelOrder(6, 7, 43)
	require.Error(t, err)
	_, err = cursors.NewPixelOrder(0, 7, 0)
	require.Error(t, err)

	_, err = cursors.NewPixelOrder(1, 43, 43)
	require.NoError(t, err)
}

// TestPixelCountLimits checks the uint32 index limit is enforced without
// overflowing the multiplication.
func TestPixelCountLimits(t *testing.T) {
	n, err := cursors.PixelCount(65536, 65535)
	require.NoError(t, err)
	require.Equal(t, 65536*65535, n)

	for _, d := range [][2]int{{65536, 65536}, {1 << 40, 1 << 40}, {1 << 62, 4}, {0, 5}, {5, -1}} {
		_, err := cursors.PixelCount(d[0], d[1])
		require.Error(t, err, "%dx%d", d[0], d[1])
		_, err = cursors.NewPixelOrder(d[0], d[1], 0)
		require.Error(t, err, "%dx%d", d[0], d[1])
	}
}

// TestPixelGroupsGolden pins the grouped layout: the public partition of the
// pixels after the salt prefix and the secret order within a group. Like
// TestPixelOrderGolden, a failure means every grouped image is broken: revert
// the change or treat it as a deliberate format bump.
func TestPixelGroupsGolden(t *testing.T) {
	var key [32]byte
	for i := range key {
		key[i] = byte(i)
	}
	salt := make([]byte, 16)
	for i := range salt {
		salt[i] = byte(0xa0 + i)
	}
	order, err := cursors.NewPixelOrder(64, 48, 43)
	require.NoError(t, err)
	before := append([]uint32(nil), order...)
	g0, g1 := cursors.PixelGroups(order, 43, salt)
	require.Equal(t, before, order, "PixelGroups must not modify its input")

	// 64×48 − 43 = 3029 pixels: floor and ceil of half.
	require.Len(t, g0, 1514)
	require.Len(t, g1, 1515)
	require.Equal(t, []uint32{2942, 2311, 235, 1318, 1662, 1712, 1291, 2833}, g0[:8])
	require.Equal(t, []uint32{2778, 1722, 903, 1045, 2766, 360, 2768, 2161}, g1[:8])
	require.Equal(t, []uint32{1559, 2318, 1996, 2577}, g1[len(g1)-4:])

	s0 := cursors.ShuffleGroup(g0, key)
	require.Equal(t, []uint32{304, 1534, 2097, 2882, 316, 2767, 1482, 2047}, s0[:8])
	require.Equal(t, []uint32{2726, 1040, 947, 2904}, s0[len(s0)-4:])
}

// TestPixelGroupsPartition checks that the groups are disjoint, avoid the
// salt prefix, cover every other pixel, and depend on the salt.
func TestPixelGroupsPartition(t *testing.T) {
	for _, tc := range []struct{ w, h, k int }{{64, 48, 43}, {9, 9, 16}, {1, 44, 43}, {200, 3, 128}} {
		order, err := cursors.NewPixelOrder(tc.w, tc.h, tc.k)
		require.NoError(t, err)
		g0, g1 := cursors.PixelGroups(order, tc.k, []byte("salt-a"))
		require.Equal(t, (tc.w*tc.h-tc.k)/2, len(g0))
		seen := make(map[uint32]int, tc.w*tc.h)
		for _, idx := range order[:tc.k] {
			seen[idx]++
		}
		require.ElementsMatch(t, g0, cursors.ShuffleGroup(g0, [32]byte{9}), "ShuffleGroup must permute its group")
		for _, idx := range append(append([]uint32(nil), g0...), g1...) {
			seen[idx]++
		}
		require.Len(t, seen, tc.w*tc.h, "%dx%d: not every pixel covered", tc.w, tc.h)
		for idx, n := range seen {
			require.Equal(t, 1, n, "%dx%d: pixel %d appears %d times", tc.w, tc.h, idx, n)
		}
		if tc.w*tc.h-tc.k > 4 {
			h0, _ := cursors.PixelGroups(order, tc.k, []byte("salt-b"))
			require.NotEqual(t, g0, h0, "%dx%d: partition must depend on the salt", tc.w, tc.h)
		}
	}
}
