package modeltrace

import (
	"math"
	"sort"
)

func extractModelFree(a []int) (h, pl, dyn []float64) {
	l := len(a)
	lf := float64(l)
	z := mapped(a, func(v int) int { return v - 1 })
	cnt := counts(z, 355)
	var entropy float64
	for _, c := range cnt {
		if c > 0 {
			p := c / lf
			entropy -= p * math.Log(p) / math.Log(355)
		}
	}
	b16 := mapped(z, func(v int) int { return v * 16 / 355 })
	b8 := mapped(z, func(v int) int { return v * 8 / 355 })
	m10 := mapped(a, func(v int) int { return v % 10 })
	segH := make([][]float64, 4)
	var segMeans, segStd []float64
	for k := range 4 {
		lo, hi := k*l/4, (k+1)*l/4
		sub := z[lo:hi]
		if len(sub) > 0 {
			segH[k] = hellinger(mapped(sub, func(v int) int { return v * 16 / 355 }), 16, .1)
			v := floats(sub)
			segMeans = append(segMeans, mean(v)/355)
			segStd = append(segStd, deviation(v)/355)
		} else {
			segH[k] = filled(16, .25)
			segMeans = append(segMeans, .5)
			segStd = append(segStd, .28)
		}
	}
	diffs, ad, scaledAd := make([]float64, max(l-1, 0)), make([]float64, max(l-1, 0)), make([]float64, max(l-1, 0))
	signs := make([]float64, 3)
	small := make([]float64, 7)
	for i := range diffs {
		d := float64(a[i+1] - a[i])
		diffs[i], ad[i], scaledAd[i] = d, math.Abs(d), math.Abs(d)/355
		signs[int(sign(d))+1]++
		for j, k := range []float64{1, 2, 3, 5, 10, 20, 50} {
			small[j] += indicator(math.Abs(d) <= k)
		}
	}
	for i := range signs {
		signs[i] /= float64(max(l-1, 1))
	}
	for i := range small {
		small[i] /= float64(max(l-1, 1))
	}
	acf := make([]float64, 8)
	af := floats(a)
	zc := make([]float64, l)
	am := mean(af)
	for i, v := range af {
		zc[i] = v - am
	}
	den := dot(zc, zc) + 1e-9
	for lag := 1; lag <= 8; lag++ {
		if l > lag {
			acf[lag-1] = dot(zc[:l-lag], zc[lag:]) / den
		}
	}
	seen := map[int]int{}
	var rep []int
	firstDup := 1.0
	for i, v := range a {
		if last, ok := seen[v]; ok {
			if len(rep) == 0 {
				firstDup = float64(i) / lf
			}
			rep = append(rep, i-last)
		}
		seen[v] = i
	}
	lagHist := make([]float64, 11)
	edges := []int{1, 2, 4, 8, 16, 32, 64, 128, 256, 400}
	for _, r := range rep {
		ix := sort.Search(len(edges), func(i int) bool { return edges[i] > r })
		lagHist[ix]++
	}
	if len(rep) > 0 {
		for i := range lagHist {
			lagHist[i] /= float64(len(rep))
		}
	}
	qs := make([]float64, 19)
	u := make([]float64, l)
	for i := range qs {
		qs[i] = .05 * float64(i+1)
	}
	for i, v := range a {
		u[i] = (float64(v) - .5) / 355
	}
	cdf := quantiles(u, qs)
	for i := range cdf {
		cdf[i] -= qs[i]
	}
	spectrum := make([]float64, 16)
	var totalPower float64
	for m := range 16 {
		var re, im float64
		for i, v := range zc {
			ang := 2 * math.Pi * float64(m+1) / 34 * float64(i)
			re += v / 355 * math.Cos(ang)
			im += v / 355 * math.Sin(ang)
		}
		spectrum[m] = re*re + im*im
		totalPower += spectrum[m]
	}
	for i := range spectrum {
		spectrum[i] /= totalPower + 1e-9
	}
	turn := .5
	if len(diffs) >= 2 {
		turn = 0
		for i := 1; i < len(diffs); i++ {
			turn += indicator(diffs[i-1]*diffs[i] < 0)
		}
		turn /= float64(len(diffs) - 1)
	}
	expectedUnique := 355 * (1 - math.Pow(354.0/355, lf))
	extras := []float64{math.Log(lf / 200), lf / 400, float64(len(seen)) / lf, (float64(len(seen)) - expectedUnique) / math.Max(math.Sqrt(lf), 1), entropy, firstDup, float64(len(rep)) / lf, turn}
	h = concat(hellinger(b16, 16, .1), hellinger(m10, 10, .1), hellinger(mapped(a, func(v int) int { return v / 10 % 10 }), 10, .1), hellinger(mapped(a, func(v int) int { return v / 100 }), 4, .1), segH[0], segH[1], segMeans, segStd, signs, quantiles(scaledAd, []float64{.1, .25, .5, .75, .9, .98}), small, hellinger(transitions(b8, 1, 8), 64, .1), acf, extras, lagHist, cdf, spectrum)
	order := distinct(a)
	m := len(order)
	mf := float64(m)
	of := floats(order)
	pos := make([]float64, m)
	pl = make([]float64, 383)
	var harmonic float64
	for i, v := range order {
		pos[i] = float64(i)
		pl[v] = 1 - float64(i)/math.Max(mf, 1) - .5*mf/355
		harmonic += 1 / float64(355-i)
	}
	stats := []float64{mf / 355, (355 - mf) / 355, math.Log((mf + 1) / 200), mean(of)/355 - .5, deviation(of) / 355, of[0]/355 - .5, of[m-1]/355 - .5, mean(of[:min(10, m)])/355 - .5, mean(of[:min(30, m)])/355 - .5, mean(of[max(0, m-30):])/355 - .5, 0, 0, 0, 0, 0, harmonic / 6.5}
	if m >= 3 {
		stats[10] = correlation(pos, of)
	}
	if m >= 2 {
		for i := 1; i < m; i++ {
			d := float64(order[i] - order[i-1])
			stats[11] += math.Abs(d) / 355
			stats[12] += indicator(d == 1)
			stats[13] += indicator(d == -1)
			stats[14] += indicator(math.Abs(d) <= 5)
		}
		for i := 11; i <= 14; i++ {
			stats[i] /= float64(m - 1)
		}
	}
	copy(pl[355:], stats)
	for q := range 12 {
		lo, hi := q*m/12, (q+1)*m/12
		if hi > lo {
			pl[371+q] = mean(of[lo:hi])/355 - .5
		}
	}
	t32 := hellinger(transitions(mapped(z, func(v int) int { return v * 32 / 355 }), 1, 32), 1024, .02)
	t16 := hellinger(transitions(b16, 2, 16), 256, .05)
	for i := 0; i < len(t32); i += 4 {
		dyn = append(dyn, t32[i])
	}
	for i := 0; i < len(t16); i += 2 {
		dyn = append(dyn, t16[i])
	}
	dyn = append(dyn, hellinger(transitions(m10, 1, 10), 100, .05)...)
	dyn = append(dyn, segH[2]...)
	dyn = append(dyn, segH[3]...)
	hf := hellinger(z, 355, .1)
	for i := 0; i < 355; i += 16 {
		dyn = append(dyn, hf[i])
	}
	return h, pl, dyn
}

func extractFrequency(a []int) []float64 {
	l := len(a)
	z := mapped(a, func(v int) int { return v - 1 })
	all := counts(z, 355)
	h := hellinger(z, 355, .1)
	half := l / 2
	h1, h2 := hellinger(z[:half], 355, .05), hellinger(z[half:], 355, .05)
	var dist float64
	for i := range h1 {
		dist += (h1[i] - h2[i]) * (h1[i] - h2[i])
	}
	cos := dot(h1, h2) / (math.Sqrt(dot(h1, h1))*math.Sqrt(dot(h2, h2)) + 1e-12)
	mult := make([]float64, 7)
	for _, c := range all {
		mult[min(int(c), 6)] += 1.0 / 355
	}
	seen := map[int]int{}
	var lags []float64
	imm := 0
	for i, v := range a {
		if last, ok := seen[v]; ok {
			lag := i - last
			lags = append(lags, float64(lag)/float64(l))
			if lag <= 3 {
				imm++
			}
		}
		seen[v] = i
	}
	lagMean, q := 1.0, filled(5, 1)
	if len(lags) > 0 {
		lagMean = mean(lags)
		q = quantiles(lags, []float64{.1, .25, .5, .75, .9})
	}
	return concat(h, mult, []float64{math.Sqrt(dist), cos, float64(len(lags)) / float64(max(l, 1)), float64(imm) / float64(max(l, 1)), lagMean}, q)
}

func extractMarkov(a []int) []float64 {
	z := mapped(a, func(v int) int { return v - 1 })
	out := hellinger(z, 355, .5)
	for _, c := range chunks(z, 4) {
		out = append(out, hellinger(mapped(c, func(v int) int { return v * 16 / 355 }), 16, .5)...)
	}
	digs := mapped(a, func(v int) int { return v % 10 })
	out = append(out, hellinger(digs, 10, .5)...)
	bins := mapped(z, func(v int) int { return v * 16 / 355 })
	for _, lag := range []int{1, 2, 4} {
		out = append(out, hellinger(transitions(bins, lag, 16), 256, .5)...)
		out = append(out, hellinger(transitions(digs, lag, 10), 100, .5)...)
	}
	return out
}

func extractChunks(a []int) []float64 {
	c := chunks(mapped(a, func(v int) int { return v - 1 }), 3)
	h := make([][]float64, 3)
	for i := range c {
		h[i] = hellinger(c[i], 355, .5)
	}
	out := make([]float64, 1065)
	for i := range 355 {
		out[i] = (h[0][i] + h[1][i] + h[2][i]) / math.Sqrt(3)
		out[355+i] = (h[0][i] - h[2][i]) / math.Sqrt(2)
		out[710+i] = (h[0][i] - 2*h[1][i] + h[2][i]) / math.Sqrt(6)
	}
	return out
}

func permutations(n int) [][]int {
	var out [][]int
	var walk func([]int)
	walk = func(p []int) {
		if len(p) == n {
			out = append(out, append([]int(nil), p...))
			return
		}
		for i := range n {
			found := false
			for _, v := range p {
				found = found || v == i
			}
			if !found {
				walk(append(p, i))
			}
		}
	}
	walk(nil)
	return out
}

func extractGeometry(a []int) []float64 {
	n := len(a)
	nf := float64(n)
	af := floats(a)
	cnt := counts(mapped(a, func(v int) int { return v - 1 }), 355)
	rank := make([]float64, 355)
	var cum float64
	for i, c := range cnt {
		cum += c
		rank[i] = cum - c + .5*(c+1)
	}
	u, x, r, rx, z, rz := make([]float64, n), make([]float64, n), make([]float64, n), make([]float64, n), make([]float64, n), make([]float64, n)
	for i, v := range a {
		u[i] = (float64(v) - .5) / 355
		x[i] = 2*u[i] - 1
		r[i] = (rank[v-1] - .5) / nf
		rx[i] = 2*r[i] - 1
	}
	am, as, rm, rs := mean(af), deviation(af), mean(r), deviation(r)
	for i := range a {
		z[i] = (af[i] - am) / (as + 1e-9)
		rz[i] = (r[i] - rm) / (rs + 1e-9)
	}
	out := make([]float64, 16)
	for _, v := range x {
		p := legendre(v, 16)
		for j := range p {
			out[j] += p[j] / nf
		}
	}
	for _, k := range []int{1, 2, 3, 4, 6, 8, 12, 16, 24, 32} {
		var re, im float64
		for _, v := range u {
			ang := 2 * math.Pi * float64(k) * v
			re += math.Cos(ang)
			im += math.Sin(ang)
		}
		out = append(out, re/nf, im/nf)
	}
	qs := make([]float64, 19)
	for i := range qs {
		qs[i] = .05 * float64(i+1)
	}
	uq := quantiles(u, qs)
	for i, v := range uq {
		out = append(out, v-qs[i])
	}
	tail := []float64{mean(u), deviation(u), uq[14] - uq[4], uq[17] - uq[1], 0, 0, 0, math.Log(nf / 200)}
	for _, v := range u {
		tail[4] += indicator(v < .05) / nf
		tail[5] += indicator(v > .95) / nf
		tail[6] += indicator(v > .45 && v < .55) / nf
	}
	out = append(out, tail...)
	for _, lag := range []int{1, 2, 3, 4, 5, 6, 8, 10, 12, 16, 24, 32} {
		f := make([]float64, 13)
		for i := 0; i < n-lag; i++ {
			j := i + lag
			lv, rv, d := x[i], x[j], u[j]-u[i]
			v := []float64{z[i] * z[j], rz[i] * rz[j], lv * rv, lv * lv * rv, lv * rv * rv, lv * lv * rv * rv, math.Abs(d), d * d, d * d * d, sign(d), indicator(math.Abs(d) < .02), indicator(math.Abs(d) < .10), rx[i] * rx[j]}
			for k := range f {
				f[k] += v[k] / float64(n-lag)
			}
		}
		out = append(out, f...)
	}
	for _, v := range [][]float64{x, rx} {
		for _, lag := range []int{1, 2} {
			f := make([]float64, 9)
			for i := 0; i < n-lag; i++ {
				lv, rv := v[i], v[i+lag]
				d := rv - lv
				vals := []float64{lv * rv, lv * lv * rv, lv * rv * rv, lv * lv * rv * rv, math.Abs(d), d * d, d * d * d, sign(d), indicator(math.Abs(d) < .1)}
				for k := range f {
					f[k] += vals[k] / float64(n-lag)
				}
			}
			out = append(out, f...)
		}
		for _, blk := range chunks(v, 4) {
			f := make([]float64, 4)
			if len(blk) >= 2 {
				f[0], f[1] = mean(blk), deviation(blk)
				for i := 1; i < len(blk); i++ {
					d := blk[i] - blk[i-1]
					f[2] += math.Abs(d) / float64(len(blk)-1)
					f[3] += indicator(d > 0) / float64(len(blk)-1)
				}
			}
			out = append(out, f...)
		}
		bins := make([]int, n)
		for i, a := range v {
			bins[i] = min(max(int(math.Floor((a+1)*2)), 0), 3)
		}
		out = append(out, frequencies(transitions(bins, 1, 4), 16)...)
	}
	if n >= 4 {
		for _, k := range []int{3, 4} {
			cs := map[int]int{}
			ties := 0
			for i := 0; i < n-k+1; i++ {
				ix := make([]int, k)
				for j := range ix {
					ix[j] = j
				}
				sort.SliceStable(ix, func(j, h int) bool { return a[i+ix[j]] < a[i+ix[h]] })
				key := 0
				tie := false
				for j := range k {
					key = key*k + ix[j]
					for h := 0; h < j; h++ {
						tie = tie || a[i+j] == a[i+h]
					}
				}
				cs[key]++
				if tie {
					ties++
				}
			}
			for _, p := range permutations(k) {
				key := 0
				for _, v := range p {
					key = key*k + v
				}
				out = append(out, float64(cs[key])/float64(n-k+1))
			}
			out = append(out, float64(ties)/float64(n-k+1))
		}
	} else {
		out = append(out, make([]float64, 32)...)
	}
	for _, digs := range [][]int{mapped(a, func(v int) int { return v % 10 }), mapped(a, func(v int) int { return v / 10 % 10 })} {
		for _, lag := range []int{1, 2, 4, 8} {
			if n > lag {
				md := make([]int, n-lag)
				for i := range md {
					md[i] = (digs[i+lag] - digs[i] + 10) % 10
				}
				out = append(out, frequencies(md, 10)...)
			} else {
				out = append(out, filled(10, .1)...)
			}
		}
	}
	f := make([]float64, 5)
	if n >= 3 {
		for i := 1; i < n-1; i++ {
			p, d := z[i]-z[i-1], z[i+1]-z[i]
			vals := []float64{p * d, math.Abs(p) - math.Abs(d), indicator(sign(p) != sign(d)), math.Abs(d + p), math.Abs(d - p)}
			for j := range f {
				f[j] += vals[j] / float64(n-2)
			}
		}
	}
	out = append(out, f...)
	return out
}
