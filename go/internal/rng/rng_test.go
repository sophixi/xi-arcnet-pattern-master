package rng

import (
	"math"
	"slices"
	"testing"
)

// The numbers numpy 2.5.5 gives for: r = default_rng(11); r.random(2), r.random(3, dtype=float32),
// r.integers(0, 12, 5), r.poisson(2.3, 6), r.random()
func TestSameNumbersAsNumpy(t *testing.T) {
	r := New()
	near := func(got, want float64) {
		t.Helper()
		if math.Abs(got-want) > 1e-7 {
			t.Errorf("got %v, want %v", got, want)
		}
	}
	near(r.Float64(), 0.1285702)
	near(r.Float64(), 0.49927786)
	near(float64(r.Float32()), 0.5900328)
	near(float64(r.Float32()), 0.6014983)
	near(float64(r.Float32()), 0.7121722)
	var ints, counts []int
	for range 5 {
		ints = append(ints, r.Intn(12))
	}
	for range 6 {
		counts = append(counts, r.Poisson(2.3))
	}
	if !slices.Equal(ints, []int{0, 5, 1, 4, 11}) || !slices.Equal(counts, []int{0, 2, 3, 2, 4, 2}) {
		t.Errorf("integers %v, poisson %v", ints, counts)
	}
	near(r.Float64(), 0.5915953039490435)
}

// r = default_rng(11); r.poisson(10, 40), r.poisson(250.5, 40), r.random()
func TestLargerPoisson(t *testing.T) {
	r := New()
	var ten, many []int
	for range 40 {
		ten = append(ten, r.Poisson(10))
	}
	for range 40 {
		many = append(many, r.Poisson(250.5))
	}
	if !slices.Equal(ten, []int{6, 11, 4, 17, 9, 12, 6, 12, 13, 10, 8, 7, 14, 10, 5, 9, 12, 15, 8, 15, 8, 10, 3, 14, 8, 5, 10, 12, 4, 15, 13, 5, 8, 10, 7, 16, 9, 12, 4, 12}) ||
		!slices.Equal(many, []int{258, 232, 231, 263, 244, 238, 219, 257, 250, 256, 209, 253, 242, 244, 242, 276, 224, 260, 266, 231, 261, 263, 265, 231, 250, 255, 238, 244, 240, 247, 259, 226, 253, 232, 265, 275, 241, 243, 245, 272}) {
		t.Errorf("%v\n%v", ten, many)
	}
	if got := r.Float64(); got != 0.7446787391543124 {
		t.Errorf("got %v after", got)
	}
}
