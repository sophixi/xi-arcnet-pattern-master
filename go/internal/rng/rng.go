// Package rng makes the same random numbers as numpy's default_rng(11), which every pattern of the Python app starts
// from. That way the random patterns (Noise, Fire, Twinkle...) can be checked light by light against it too.
package rng

import (
	"math"
	"math/bits"
)

// PCG is numpy's PCG64 generator. It's a plain value: copying it copies where it is.
type PCG struct {
	hi, lo       uint64 // state
	incHi, incLo uint64
	half         uint32 // the unused half of the last 64-bit number, for 32-bit draws
	hasHalf      bool
}

// New is numpy.random.default_rng(11).
func New() PCG {
	return PCG{hi: seedHi, lo: seedLo, incHi: incHi, incLo: incLo}
}

const (
	mulHi, mulLo   = 2549297995355413924, 4865540595714422341
	seedHi, seedLo = 7710392338900243704, 12230647357394389358
	incHi, incLo   = 430282914771530179, 12682161369169425227
)

func (p *PCG) next64() uint64 {
	h, l := bits.Mul64(p.lo, mulLo)
	h += p.hi*mulLo + p.lo*mulHi
	var c uint64
	p.lo, c = bits.Add64(l, p.incLo, 0)
	p.hi, _ = bits.Add64(h, p.incHi, c)
	return bits.RotateLeft64(p.hi^p.lo, -int(p.hi>>58))
}

func (p *PCG) next32() uint32 {
	if p.hasHalf {
		p.hasHalf = false
		return p.half
	}
	n := p.next64()
	p.hasHalf, p.half = true, uint32(n>>32)
	return uint32(n)
}

// Float64 is rng.random(): 0 up to 1.
func (p *PCG) Float64() float64 { return float64(p.next64()>>11) / (1 << 53) }

// Float32 is rng.random(dtype=float32).
func (p *PCG) Float32() float32 { return float32(p.next32()>>8) / (1 << 24) }

// Intn is rng.integers(0, n).
func (p *PCG) Intn(n int) int {
	if n <= 1 {
		return 0
	}
	excl := uint32(n)
	m := uint64(p.next32()) * uint64(excl)
	if left := uint32(m); left < excl {
		for threshold := -excl % excl; left < threshold; left = uint32(m) {
			m = uint64(p.next32()) * uint64(excl)
		}
	}
	return int(m >> 32)
}

// Poisson is rng.poisson(lam).
func (p *PCG) Poisson(lam float64) int {
	if lam <= 0 {
		return 0
	}
	if lam >= 10 {
		return p.manyPoisson(lam)
	}
	limit, prod := math.Exp(-lam), 1.0
	for n := 0; ; n++ {
		if prod *= p.Float64(); prod <= limit {
			return n
		}
	}
}

// manyPoisson is numpy's method for larger numbers: Hormann's transformed rejection (PTRS, 1993).
func (p *PCG) manyPoisson(lam float64) int {
	b := 0.931 + 2.53*math.Sqrt(lam)
	a := -0.059 + 0.02483*b
	invAlpha := 1.1239 + 1.1328/(b-3.4)
	vr := 0.9277 - 3.6224/(b-2)
	for {
		u, v := p.Float64()-0.5, p.Float64()
		us := 0.5 - math.Abs(u)
		k := math.Floor((2*a/us+b)*u + lam + 0.43)
		if us >= 0.07 && v <= vr {
			return int(k)
		}
		if k < 0 || us < 0.013 && v > us {
			continue
		}
		facK, _ := math.Lgamma(k + 1)
		if math.Log(v)+math.Log(invAlpha)-math.Log(a/(us*us)+b) <= -lam+k*math.Log(lam)-facK {
			return int(k)
		}
	}
}

// Many is n numbers from `from` up to `from` + `spread`.
func (p *PCG) Many(n int, spread, from float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = from + p.Float64()*spread
	}
	return out
}
