package modeltrace

import (
	"math"
	"slices"
	"sort"
	"strconv"
)

const alphabetSize = 355

func concat(parts ...[]float64) []float64 {
	n := 0
	for _, p := range parts {
		n += len(p)
	}
	out := make([]float64, 0, n)
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}

func mean(v []float64) float64 {
	var s float64
	for _, x := range v {
		s += x
	}
	return s / float64(len(v))
}
func deviation(v []float64) float64 {
	m := mean(v)
	var s float64
	for _, x := range v {
		s += (x - m) * (x - m)
	}
	return math.Sqrt(s / float64(len(v)))
}
func correlation(a, b []float64) float64 {
	if len(a) < 2 {
		return 0
	}
	ma, mb := mean(a), mean(b)
	var aa, bb, ab float64
	for i, x := range a {
		da, db := x-ma, b[i]-mb
		aa += da * da
		bb += db * db
		ab += da * db
	}
	d := math.Sqrt(aa * bb)
	if d <= 1e-12 {
		return 0
	}
	return ab / d
}
func quantiles(v, qs []float64) []float64 {
	s := slices.Clone(v)
	slices.Sort(s)
	out := make([]float64, len(qs))
	if len(s) == 0 {
		return out
	}
	for i, q := range qs {
		p := q * float64(len(s)-1)
		lo := int(math.Floor(p))
		hi := min(lo+1, len(s)-1)
		out[i] = s[lo] + (p-float64(lo))*(s[hi]-s[lo])
	}
	return out
}
func mapped(a []int, f func(int) int) []int {
	out := make([]int, len(a))
	for i, v := range a {
		out[i] = f(v)
	}
	return out
}
func counts(a []int, n int) []float64 {
	out := make([]float64, n)
	for _, v := range a {
		out[v]++
	}
	return out
}
func hellinger(a []int, n int, alpha float64) []float64 {
	out := counts(a, n)
	d := float64(len(a)) + float64(n)*alpha
	for i := range out {
		out[i] = math.Sqrt((out[i] + alpha) / d)
	}
	return out
}
func frequencies(a []int, n int) []float64 {
	out := counts(a, n)
	for i := range out {
		out[i] /= float64(max(len(a), 1))
	}
	return out
}
func floats(a []int) []float64 {
	out := make([]float64, len(a))
	for i, v := range a {
		out[i] = float64(v)
	}
	return out
}
func filled(n int, x float64) []float64 {
	out := make([]float64, n)
	for i := range out {
		out[i] = x
	}
	return out
}
func sign(x float64) float64 {
	if x < 0 {
		return -1
	}
	if x > 0 {
		return 1
	}
	return 0
}
func indicator(x bool) float64 {
	if x {
		return 1
	}
	return 0
}
func chunks[T any](a []T, k int) [][]T {
	out := make([][]T, k)
	pos := 0
	for i := range k {
		n := len(a) / k
		if i < len(a)%k {
			n++
		}
		out[i] = a[pos : pos+n]
		pos += n
	}
	return out
}
func distinct(a []int) []int {
	var seen [alphabetSize]bool
	out := make([]int, 0, alphabetSize)
	for _, v := range a {
		z := v - 1
		if !seen[z] {
			seen[z] = true
			out = append(out, z)
		}
	}
	return out
}
func legendre(x float64, n int) []float64 {
	out := make([]float64, n)
	if n == 0 {
		return out
	}
	out[0] = x
	p0, p1 := 1.0, x
	for k := 1; k < n; k++ {
		p2 := (float64(2*k+1)*x*p1 - float64(k)*p0) / float64(k+1)
		out[k] = p2
		p0, p1 = p1, p2
	}
	return out
}
func transitions(a []int, lag, base int) []int {
	out := make([]int, max(len(a)-lag, 0))
	for i := range out {
		out[i] = a[i]*base + a[i+lag]
	}
	return out
}
func ngrams(a []int, k, base int) []int {
	out := make([]int, max(len(a)-k+1, 0))
	for i := range out {
		for j := range k {
			out[i] = out[i]*base + a[i+j]
		}
	}
	return out
}
func independence(a, b []int, na, nb int) []float64 {
	out := make([]float64, na*nb)
	n := len(a)
	if n == 0 {
		return out
	}
	pa, pb := counts(a, na), counts(b, nb)
	for i := range a {
		out[a[i]*nb+b[i]]++
	}
	for i := range pa {
		pa[i] = (pa[i] + .5) / (float64(n) + .5*float64(na))
	}
	for i := range pb {
		pb[i] = (pb[i] + .5) / (float64(n) + .5*float64(nb))
	}
	for i := range pa {
		for j := range pb {
			e := pa[i] * pb[j]
			out[i*nb+j] = (out[i*nb+j]/float64(n) - e) / math.Sqrt(e/float64(n)+1e-3)
		}
	}
	return out
}

func extractTaboo(a []int) []float64 {
	l := len(a)
	den := math.Max(float64(l*(l-1)), 1)
	radii := []int{1, 2, 5, 12, 25}
	ps := [][]int{mapped(a, func(v int) int { return v - 1 }), mapped(a, func(v int) int { return (v - 1) * 32 / 355 }), mapped(a, func(v int) int { return (v - 1) * 16 / 355 }), mapped(a, func(v int) int { return (v - 1) * 8 / 355 }), mapped(a, func(v int) int { return v % 10 }), mapped(a, func(v int) int { return v / 10 % 10 }), mapped(a, func(v int) int { return v / 100 }), mapped(a, func(v int) int {
		if v >= 100 {
			return 2
		}
		if v >= 10 {
			return 1
		}
		return 0
	}), mapped(a, func(v int) int { return v & 1 }), mapped(a, func(v int) int { return v % 5 }), mapped(a, func(v int) int { return v & 7 })}
	e0 := make([]float64, 16)
	sizes := []int{355, 32, 16, 8, 10, 10, 4, 3, 2, 5, 8}
	for d, p := range ps {
		for _, c := range counts(p, sizes[d]) {
			e0[d] += c * (c - 1) / den
		}
	}
	cnt := counts(ps[0], 355)
	for r, rad := range radii {
		var pairs float64
		for z, c := range cnt {
			for j := max(0, z-rad); j <= min(354, z+rad); j++ {
				pairs += c * cnt[j]
			}
		}
		e0[11+r] = math.Max((pairs-float64(l))/den, 0)
	}
	out := make([]float64, 16*18+35)
	maxK := min(36, l-1)
	for d := range 16 {
		obs := make([]float64, max(maxK, 0))
		for k := 1; k <= maxK; k++ {
			for i := k; i < l; i++ {
				match := false
				if d < 11 {
					match = ps[d][i] == ps[d][i-k]
				} else {
					match = absInt(a[i]-a[i-k]) <= radii[d-11]
				}
				if match {
					obs[k-1]++
				}
			}
		}
		v := math.Max(e0[d]*(1-e0[d]), 1e-4)
		for k := 1; k <= min(16, maxK); k++ {
			n := float64(l - k)
			out[d*18+k-1] = (obs[k-1]/n - e0[d]) / math.Sqrt(v/n+2e-4)
		}
		for b, bounds := range [][2]int{{17, min(24, maxK)}, {25, maxK}} {
			if bounds[0] > bounds[1] {
				continue
			}
			var sum, n float64
			for k := bounds[0]; k <= bounds[1]; k++ {
				sum += obs[k-1]
				n += float64(l - k)
			}
			out[d*18+16+b] = (sum/n - e0[d]) / math.Sqrt(v/n+2e-4)
		}
	}
	for wi, w := range []int{3, 5, 8, 12, 20} {
		if l <= w {
			continue
		}
		for j, d := range []int{0, 12, 13, 14, 4, 5, 2} {
			var hits float64
			for i := w; i < l; i++ {
				for k := 1; k <= w; k++ {
					match := false
					if d < 11 {
						match = ps[d][i] == ps[d][i-k]
					} else {
						match = absInt(a[i]-a[i-k]) <= radii[d-11]
					}
					if match {
						hits++
						break
					}
				}
			}
			e := 1 - math.Pow(1-min(e0[d], .999), float64(w))
			v := math.Max(e*(1-e), 1e-4)
			out[288+wi*7+j] = (hits/float64(l-w) - e) / math.Sqrt(v/float64(l-w)+5e-4)
		}
	}
	return out
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

func extractGrammar(a []int) []float64 {
	l := len(a)
	z := mapped(a, func(v int) int { return v - 1 })
	b16 := mapped(z, func(v int) int { return v * 16 / 355 })
	un := mapped(a, func(v int) int { return v % 10 })
	te := mapped(a, func(v int) int { return v / 10 % 10 })
	hu := mapped(a, func(v int) int { return v / 100 })
	dl := mapped(a, func(v int) int {
		if v >= 100 {
			return 2
		}
		if v >= 10 {
			return 1
		}
		return 0
	})
	ds := mapped(a, func(v int) int { return v/100 + v/10%10 + v%10 - 1 })
	var out []float64
	for _, p := range []struct {
		v         []int
		lag, base int
	}{{b16, 1, 16}, {b16, 2, 16}, {un, 1, 10}, {un, 2, 10}} {
		if l > p.lag {
			out = append(out, independence(p.v[:l-p.lag], p.v[p.lag:], p.base, p.base)...)
		} else {
			out = append(out, make([]float64, p.base*p.base)...)
		}
	}
	for _, p := range []struct {
		v    []int
		base int
	}{{dl, 3}, {hu, 4}} {
		if l >= 3 {
			out = append(out, independence(p.v[:l-1], p.v[1:], p.base, p.base)...)
			if p.base == 4 {
				out = append(out, independence(p.v[:l-2], p.v[2:], 4, 4)...)
			}
			prob := counts(p.v, p.base)
			for i := range prob {
				prob[i] = (prob[i] + .5) / (float64(l) + .5*float64(p.base))
			}
			c := counts(ngrams(p.v, 3, p.base), p.base*p.base*p.base)
			for i := range p.base {
				for j := range p.base {
					for k := range p.base {
						e := prob[i] * prob[j] * prob[k]
						ix := (i*p.base+j)*p.base + k
						out = append(out, (c[ix]/float64(l-2)-e)/math.Sqrt(e/float64(l-2)+1e-3))
					}
				}
			}
		} else {
			n := 36
			if p.base == 4 {
				n = 96
			}
			out = append(out, make([]float64, n)...)
		}
	}
	var tg, ug []int
	for i, v := range a {
		if v >= 10 {
			tg = append(tg, te[i])
			ug = append(ug, un[i])
		}
	}
	if len(tg) >= 5 {
		out = append(out, independence(tg, ug, 10, 10)...)
	} else {
		out = append(out, make([]float64, 100)...)
	}
	m5 := mapped(a, func(v int) int { return v % 5 })
	if l >= 3 {
		out = append(out, independence(m5[:l-1], m5[1:], 5, 5)...)
		out = append(out, hellinger(ds, 20, .15)...)
	} else {
		out = append(out, make([]float64, 45)...)
	}
	lex := make([][]float64, 9)
	for i := range lex {
		lex[i] = make([]float64, l)
	}
	tail := make([]float64, 6)
	for i, v := range a {
		lex[0][i] = float64(v & 1)
		lex[1][i] = indicator(v%5 == 0)
		lex[2][i] = indicator(v%10 == 0)
		lex[3][i] = indicator(v&1 == 1 && v%5 != 0)
		prime := v >= 2
		for d := 2; d*d <= v; d++ {
			if v%d == 0 {
				prime = false
				break
			}
		}
		lex[4][i] = indicator(prime)
		s := strconv.Itoa(v)
		rep, pal, asc, desc := len(s) >= 2, len(s) >= 2, len(s) >= 2, len(s) >= 2
		odd, even := true, true
		for k := range s {
			rep = rep && s[k] == s[0]
			pal = pal && s[k] == s[len(s)-1-k]
			if k > 0 {
				asc = asc && s[k-1] < s[k]
				desc = desc && s[k-1] > s[k]
			}
			odd = odd && int(s[k]-'0')%2 == 1
			even = even && int(s[k]-'0')%2 == 0
		}
		lex[5][i] = indicator(rep)
		lex[6][i] = indicator(pal)
		lex[7][i] = indicator(asc)
		lex[8][i] = indicator(desc)
		tail[0] += indicator(odd)
		tail[1] += indicator(even)
		tail[2] += indicator(un[i] == te[i])
		tail[3] += indicator(v >= 100 && (hu[i] == te[i] || te[i] == un[i] || hu[i] == un[i]))
		tail[4] += indicator(v%25 == 0)
		tail[5] += indicator(v%12 == 0)
	}
	for _, p := range lex {
		m := mean(p)
		ac := 0.0
		if l >= 2 {
			for i := 1; i < l; i++ {
				ac += p[i-1] * p[i]
			}
			ac = (ac/float64(l-1) - m*m) / math.Sqrt(math.Max(m*(1-m), 1e-3)/float64(l-1)+1e-3)
		}
		out = append(out, m, ac)
	}
	for _, x := range tail {
		out = append(out, x/float64(max(l, 1)))
	}
	out = append(out, hellinger(dl, 3, .25)...)
	if l >= 4 {
		for _, p := range []struct {
			k     int
			alpha float64
		}{{2, .20}, {3, .12}, {4, .06}} {
			out = append(out, hellinger(ngrams(dl, p.k, 3), int(math.Pow(3, float64(p.k))), p.alpha)...)
		}
	} else {
		out = append(out, make([]float64, 117)...)
	}
	if l >= 3 {
		out = append(out, hellinger(transitions(hu, 1, 4), 16, .15)...)
		out = append(out, hellinger(transitions(hu, 2, 4), 16, .15)...)
		out = append(out, hellinger(ngrams(hu, 3, 4), 64, .08)...)
	} else {
		out = append(out, make([]float64, 96)...)
	}
	if len(tg) >= 5 {
		vals := make([]int, len(tg))
		for i := range vals {
			vals[i] = tg[i]*10 + ug[i]
		}
		out = append(out, hellinger(vals, 100, .08)...)
	} else {
		out = append(out, filled(100, .1)...)
	}
	if l >= 4 {
		m2 := mapped(a, func(v int) int { return v & 1 })
		out = append(out, hellinger(ngrams(m2, 3, 2), 8, .20)...)
		out = append(out, hellinger(ngrams(m2, 4, 2), 16, .15)...)
		m3, m4 := mapped(a, func(v int) int { return v % 3 }), mapped(a, func(v int) int { return v & 3 })
		out = append(out, independence(m3[:l-1], m3[1:], 3, 3)...)
		out = append(out, independence(m4[:l-1], m4[1:], 4, 4)[:15]...)
		dd := make([]int, l-1)
		for i := range dd {
			dd[i] = min(max(ds[i+1]-ds[i]+12, 0), 23)
		}
		out = append(out, hellinger(dd, 24, .15)...)
	} else {
		out = append(out, make([]float64, 72)...)
	}
	return out
}

type sparseEvent struct {
	index int
	value float64
}

func extractSparseEvents(a []int) []sparseEvent {
	l := len(a)
	if l < 2 {
		return nil
	}
	groups := make([]map[int]int, 3)
	for i := range groups {
		groups[i] = make(map[int]int)
	}
	z := mapped(a, func(v int) int { return v - 1 })
	b32 := mapped(z, func(v int) int { return v * 32 / 355 })
	b16 := mapped(z, func(v int) int { return v * 16 / 355 })
	b8 := mapped(z, func(v int) int { return v * 8 / 355 })
	un := mapped(a, func(v int) int { return v % 10 })
	te := mapped(a, func(v int) int { return v / 10 % 10 })
	dl := mapped(a, func(v int) int {
		if v >= 100 {
			return 2
		}
		if v >= 10 {
			return 1
		}
		return 0
	})
	edges := []int{-200, -135, -90, -60, -40, -26, -17, -11, -7, -4, -3, -2, -1, 0, 1, 2, 3, 5, 8, 12, 18, 27, 41, 61, 91, 136, 201}
	for i := 0; i < l-1; i++ {
		for _, ix := range []int{z[i]*355 + z[i+1], 126025 + b32[i]*355 + z[i+1], 137385 + z[i]*32 + b32[i+1]} {
			groups[0][ix]++
		}
		if l >= 4 {
			d := a[i+1] - a[i]
			step := sort.Search(len(edges), func(j int) bool { return edges[j] > d })
			for _, ix := range []int{171465 + b32[i]*32 + b32[i+1], 173769 + d + 354, 175187 + b32[i]*28 + step, 177595 + (te[i]*10+un[i])*10 + te[i+1]} {
				groups[0][ix]++
			}
		}
	}
	if l >= 4 {
		for i := 0; i < l-2; i++ {
			for _, ix := range []int{148745 + b32[i]*355 + z[i+2], 160105 + z[i]*32 + b32[i+2], 172489 + b32[i]*32 + b32[i+2], 174478 + a[i+2] - a[i] + 354, 176083 + (b8[i]*8+b8[i+1])*8 + b8[i+2], 176595 + (un[i]*10+un[i+1])*10 + un[i+2], 178595 + (dl[i]*3+dl[i+1])*3 + dl[i+2]} {
				groups[1][ix]++
			}
		}
		for i := 0; i < l-3; i++ {
			groups[2][173513+b16[i]*16+b16[i+3]]++
		}
	}
	var out []sparseEvent
	for lag, g := range groups {
		for ix, c := range g {
			out = append(out, sparseEvent{ix, float64(c) / float64(l-lag-1)})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].index < out[j].index })
	return out
}

func dot(a, b []float64) float64 {
	var s float64
	for i, x := range a {
		s += x * b[i]
	}
	return s
}
func normalize(a []float64) []float64 {
	n := math.Max(math.Sqrt(dot(a, a)), 1e-12)
	for i := range a {
		a[i] /= n
	}
	return a
}
