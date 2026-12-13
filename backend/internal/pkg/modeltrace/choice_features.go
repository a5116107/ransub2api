package modeltrace

import (
	"math"
	"sort"
	"sync"
)

type choiceTables struct {
	res, marginal [][]float64
	permutations  [][]int
	jump          [][]int
}

var v6ChoiceTables = sync.OnceValue(func() *choiceTables {
	t := &choiceTables{res: make([][]float64, 355), marginal: make([][]float64, 355), jump: make([][]int, 355)}
	for z := range 355 {
		v := z + 1
		t.res[z] = append(legendre(2*(float64(v)-.5)/355-1, 12), make([]float64, 20)...)
		t.res[z][12+v%10] = 1
		t.res[z][22+v/10%10] = 1
		m := legendre(2*float64(z)/354-1, 8)
		for _, d := range []int{v % 10, v / 10 % 10} {
			for k := 1; k <= 5; k++ {
				m = append(m, math.Cos(2*math.Pi*float64(k*d)/10))
			}
			for k := 1; k <= 4; k++ {
				m = append(m, math.Sin(2*math.Pi*float64(k*d)/10))
			}
		}
		t.marginal[z] = append(m, legendre(2*float64(v/100)/3-1, 3)...)
		p := make([]int, 355)
		for i := range p {
			p[i] = i
		}
		sort.SliceStable(p, func(i, j int) bool { return absInt(p[i]-z)*1000+p[i] < absInt(p[j]-z)*1000+p[j] })
		t.jump[z] = p
	}
	for k := range 3 {
		p := make([]int, 355)
		for i := range p {
			p[i] = i
		}
		sort.SliceStable(p, func(i, j int) bool {
			a, b := p[i], p[j]
			if k == 1 {
				return (a+1)%10*1000+a < (b+1)%10*1000+b
			}
			if k == 2 {
				return (a+1)/10%10*1000+a < (b+1)/10%10*1000+b
			}
			return a < b
		})
		t.permutations = append(t.permutations, p)
	}
	return t
})

func extractMarginal(a []int) []float64 {
	t := v6ChoiceTables()
	var out []float64
	for kind := range 2 {
		n, d := len(a), 29
		if kind == 1 {
			n--
			d = 4
		}
		for _, tau := range []float64{16, 64, 1e9} {
			v := make([]float64, d)
			var total float64
			for i := range n {
				w := math.Exp(-float64(i) / tau)
				total += w
				if kind == 0 {
					for j, x := range t.marginal[a[i]-1] {
						v[j] += w * x
					}
				} else {
					x := float64(absInt(a[i+1]-a[i])) / 355
					p := x
					for j := range d {
						v[j] += w * p
						p *= x
					}
				}
			}
			for j := range v {
				v[j] /= total
			}
			out = append(out, v...)
		}
	}
	return out
}

func extractCDF(order []int, marginal, hazard []float64) []float64 {
	t := v6ChoiceTables()
	remaining, sum, sum2 := make([]float64, 355), make([]float64, 32), make([]float64, 32)
	var total float64
	for j, h := range hazard {
		remaining[j] = h
		total += h
		for d, x := range t.res[j] {
			sum[d] += h * x
			sum2[d] += h * x * x
		}
	}
	hp := make([]int, 355)
	for i := range hp {
		hp[i] = i
	}
	sort.SliceStable(hp, func(i, j int) bool { return hazard[hp[i]] < hazard[hp[j]] })
	num, variance := make([]float64, 96), make([]float64, 96)
	pit := make([]float64, 30)
	w16sq := 0.0
	prev := 177
	for step, chosen := range order {
		den := math.Max(total, 1e-9)
		var norm float64
		for _, h := range remaining {
			norm += h / den
		}
		for j, x := range t.res[chosen] {
			expect := sum[j] / den
			v := math.Max(sum2[j]/den-expect*expect, 0)
			for q, tau := range []float64{16, 64, 1e10} {
				w := math.Exp(-float64(step) / tau)
				num[q*32+j] += w * (x - expect)
				variance[q*32+j] += w * w * v
			}
		}
		perms := [][]int{t.permutations[0], t.permutations[1], t.permutations[2], t.jump[prev], hp}
		w := math.Exp(-float64(step) / 16)
		w16sq += w * w
		for d, p := range perms {
			upper := 0.0
			for _, j := range p {
				upper += (remaining[j] / den) / norm
				if j == chosen {
					break
				}
			}
			mass := (remaining[chosen] / den) / norm
			lo, hi := 2*(upper-mass)-1, 2*upper-1
			ph, pl := append([]float64{1}, legendre(hi, 7)...), append([]float64{1}, legendre(lo, 7)...)
			for degree := 1; degree <= 6; degree++ {
				coord := ((ph[degree+1] - ph[degree-1]) - (pl[degree+1] - pl[degree-1])) / (2 * float64(2*degree+1)) / math.Max(mass, 1e-12)
				pit[d*6+degree-1] += w * coord
			}
		}
		h := hazard[chosen]
		total -= h
		remaining[chosen] = 0
		for d, x := range t.res[chosen] {
			sum[d] -= h * x
			sum2[d] -= h * x * x
		}
		prev = chosen
	}
	for i := range num {
		num[i] /= math.Sqrt(variance[i] + .1)
	}
	for i := range pit {
		pit[i] /= math.Sqrt(w16sq/float64(2*(i%6+1)+1) + .1)
	}
	return concat(num, marginal, pit)
}

func extractLexical(order []int, hazard []float64) []float64 {
	var out []float64
	for _, tau := range []float64{16, 64, 1e10} {
		num, v := make([]float64, 355), make([]float64, 355)
		var seen [355]bool
		total := 0.0
		for _, h := range hazard {
			total += h
		}
		for step, chosen := range order {
			den := math.Max(total, 1e-12)
			w := math.Exp(-float64(step) / tau)
			for j, h := range hazard {
				if !seen[j] {
					p := h / den
					num[j] -= w * p
					v[j] += w * w * math.Max(p-p*p, 0)
				}
			}
			num[chosen] += w
			seen[chosen] = true
			total -= hazard[chosen]
		}
		for j := range num {
			num[j] /= math.Sqrt(v[j] + .1)
		}
		out = append(out, num...)
	}
	return out
}

func extractWindowedChoice(a []int, hazard []float64) (cdf, lex []float64, orders [][]int) {
	parts := [][]int{a}
	if len(a) > 460 {
		parts = chunks(a, max(2, int(math.Floor(float64(len(a))/325+.5))))
	}
	for _, part := range parts {
		if len(parts) > 1 && len(part) < 50 {
			continue
		}
		order := distinct(part)
		c, l := extractCDF(order, extractMarginal(part), hazard), extractLexical(order, hazard)
		if cdf == nil {
			cdf = make([]float64, len(c))
			lex = make([]float64, len(l))
		}
		for i := range cdf {
			cdf[i] += c[i]
		}
		for i := range lex {
			lex[i] += l[i]
		}
		orders = append(orders, order)
	}
	for i := range cdf {
		cdf[i] /= float64(len(orders))
	}
	for i := range lex {
		lex[i] /= float64(len(orders))
	}
	return cdf, lex, orders
}

func markovBasis(u, v int) [11]float64 {
	d := absInt(v - u)
	return [11]float64{indicator(d == 0), indicator(d == 1), indicator(d == 2), indicator(d >= 3 && d <= 5), indicator(d >= 6 && d <= 12), indicator(d >= 13 && d <= 30), float64(d) / 355, indicator(v > u), indicator(v%10 == u%10), indicator(v%10 == (u+1)%10), indicator(v/100 == u/100)}
}

func lagBucket(lag int) int {
	switch {
	case lag == 2:
		return 1
	case lag == 3:
		return 2
	case lag >= 4 && lag <= 6:
		return 3
	case lag >= 7 && lag <= 12:
		return 4
	case lag >= 13 && lag <= 24:
		return 5
	case lag >= 25 && lag <= 50:
		return 6
	}
	return 0
}

func extractAR(a []int, beta, alpha []float64) []float64 {
	l := len(a)
	occ, last := make([]int, 355), make([]int, 355)
	for i := range last {
		last[i] = -10000
	}
	tokNum, tokVar, dynNum, dynVar := make([]float64, 1065), make([]float64, 1065), make([]float64, 60), make([]float64, 60)
	surprisal, ent, pit, umid := make([]float64, l), make([]float64, l), make([]float64, l), make([]float64, l)
	for i, v := range a {
		chosen := v - 1
		p := make([]float64, 355)
		lbs := make([]int, 355)
		lo, hi := 0, 0
		if i >= 2 {
			target := 2*(a[i-1]-1) - (a[i-2] - 1)
			lo, hi = min(max(target-2, 0), 355), min(max(target+3, 0), 355)
		}
		for j := range 355 {
			lb := lagBucket(min(i-last[j], 51))
			lbs[j] = lb
			logit := beta[j]
			if lb > 0 {
				logit += alpha[10+lb]
			}
			if occ[j] >= 1 {
				logit += alpha[17]
			}
			if occ[j] >= 2 {
				logit += alpha[18]
			}
			if i > 0 {
				b := markovBasis(a[i-1]-1, j)
				for k, x := range b {
					logit += x * alpha[k]
				}
			}
			if i >= 2 && j >= lo && j < hi {
				logit += alpha[19]
			}
			p[j] = logit
		}
		mx := p[0]
		for _, x := range p {
			mx = math.Max(mx, x)
		}
		var norm float64
		for j, x := range p {
			p[j] = math.Exp(x - mx)
			norm += p[j]
		}
		for j := range p {
			p[j] /= norm
		}
		obs, expect, second := make([]float64, 20), make([]float64, 20), make([]float64, 20)
		if i > 0 {
			b := markovBasis(a[i-1]-1, chosen)
			copy(obs, b[:])
			for j, prob := range p {
				b := markovBasis(a[i-1]-1, j)
				for k, x := range b {
					expect[k] += prob * x
					second[k] += prob * x * x
				}
			}
		}
		if lbs[chosen] > 0 {
			obs[10+lbs[chosen]] = 1
		}
		obs[17] = indicator(occ[chosen] >= 1)
		obs[18] = indicator(occ[chosen] >= 2)
		obs[19] = indicator(i >= 2 && chosen >= lo && chosen < hi)
		for j, prob := range p {
			if lbs[j] > 0 {
				expect[10+lbs[j]] += prob
			}
			if occ[j] >= 1 {
				expect[17] += prob
			}
			if occ[j] >= 2 {
				expect[18] += prob
			}
			if i >= 2 && j >= lo && j < hi {
				expect[19] += prob
			}
			ent[i] -= prob * math.Log(math.Max(prob, 1e-12))
			if j <= chosen {
				umid[i] += prob
			}
		}
		umid[i] -= .5 * p[chosen]
		pit[i] = 2*umid[i] - 1
		surprisal[i] = -math.Log(math.Max(p[chosen], 1e-12))
		for q, tau := range []float64{32, 128, 1e10} {
			w := math.Exp(-float64(i) / tau)
			for j, prob := range p {
				tokNum[q*355+j] += w * (indicator(j == chosen) - prob)
				tokVar[q*355+j] += w * w * prob * (1 - prob)
			}
			for k := range 20 {
				variance := expect[k] * (1 - expect[k])
				if k < 11 {
					variance = second[k] - expect[k]*expect[k]
				}
				dynNum[q*20+k] += w * (obs[k] - expect[k])
				dynVar[q*20+k] += w * w * math.Max(variance, 0)
			}
		}
		occ[chosen]++
		last[chosen] = i
	}
	for i := range tokNum {
		tokNum[i] /= math.Sqrt(tokVar[i] + .1)
	}
	for i := range dynNum {
		dynNum[i] /= math.Sqrt(dynVar[i] + .05)
	}
	tail := []float64{mean(surprisal), deviation(surprisal)}
	tail = append(tail, quantiles(surprisal, []float64{.1, .25, .5, .75, .9})...)
	for _, threshold := range []float64{4.5, 5.5, 6.5, 7.5} {
		var c float64
		for _, s := range surprisal {
			c += indicator(s > threshold)
		}
		tail = append(tail, c/float64(l))
	}
	tail = append(tail, mean(ent), deviation(ent), mean(surprisal)-mean(ent))
	stats := make([]float64, 9)
	for i, x := range pit {
		p := legendre(x, 4)
		for j := range p {
			stats[j] += p[j] / float64(l)
		}
		stats[4] += indicator(umid[i] < .05) / float64(l)
		stats[5] += indicator(umid[i] > .95) / float64(l)
	}
	if l >= 4 && deviation(surprisal) > 1e-8 {
		stats[6] = correlation(surprisal[:l-1], surprisal[1:])
	}
	if l >= 4 && deviation(pit) > 1e-8 {
		stats[7] = correlation(pit[:l-1], pit[1:])
	}
	stats[8] = math.Log(float64(l) / 300)
	return concat(tokNum, dynNum, tail, stats)
}
