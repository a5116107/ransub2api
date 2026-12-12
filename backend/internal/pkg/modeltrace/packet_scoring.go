package modeltrace

import (
	"math"
	"slices"
	"sort"
	"strconv"
)

func (n *v6Tensor) vec(k string) []float64   { return n.fields[k].vector }
func (n *v6Tensor) mat(k string) [][]float64 { return n.fields[k].matrix }
func (n *v6Tensor) num(k string) float64     { return n.fields[k].number }
func (n *v6Tensor) obj(k string) *v6Tensor   { return n.fields[k] }
func reshape(v []float64, rows, cols int) [][]float64 {
	out := make([][]float64, rows)
	for i := range rows {
		out[i] = v[i*cols : (i+1)*cols]
	}
	return out
}
func columnMean(rows [][]float64) []float64 {
	out := make([]float64, len(rows[0]))
	for _, r := range rows {
		for j, x := range r {
			out[j] += x
		}
	}
	for i := range out {
		out[i] /= float64(len(rows))
	}
	return out
}
func columnSum(rows [][]float64) []float64 {
	out := columnMean(rows)
	for i := range out {
		out[i] *= float64(len(rows))
	}
	return out
}
func transform(row, mu, sc []float64) []float64 {
	out := make([]float64, len(row))
	for i, x := range row {
		out[i] = (x - mu[i]) / sc[i]
	}
	return out
}
func project(row []float64, m [][]float64) []float64 {
	out := make([]float64, len(m))
	for i, r := range m {
		out[i] = dot(row, r)
	}
	return out
}
func selectColumns(row []float64, cols []int) []float64 {
	out := make([]float64, len(cols))
	for i, c := range cols {
		out[i] = row[c]
	}
	return out
}
func indexRanges(bounds ...[2]int) []int {
	var out []int
	for _, b := range bounds {
		for i := b[0]; i < b[1]; i++ {
			out = append(out, i)
		}
	}
	return out
}

var stableCDFColumns = indexRanges([2]int{0, 64}, [2]int{86, 154}, [2]int{195, 225})
var subliminalColumns = indexRanges([2]int{0, 12}, [2]int{22, 44}, [2]int{54, 64}, [2]int{86, 96}, [2]int{96, 104}, [2]int{113, 125}, [2]int{125, 133}, [2]int{142, 154}, [2]int{195, 225})
var macroColumns = func() []int {
	var out []int
	for i := range 225 {
		if !slices.Contains(subliminalColumns, i) {
			out = append(out, i)
		}
	}
	return out
}()

func logSumExp(v []float64) float64 {
	mx := math.Inf(-1)
	for _, x := range v {
		mx = math.Max(mx, x)
	}
	if math.IsInf(mx, 0) {
		return mx
	}
	var sum float64
	for _, x := range v {
		sum += math.Exp(x - mx)
	}
	return mx + math.Log(sum)
}
func logAdd(a, b float64) float64 {
	if math.IsInf(a, -1) {
		return b
	}
	if math.IsInf(b, -1) {
		return a
	}
	mx := math.Max(a, b)
	return mx + math.Log(math.Exp(a-mx)+math.Exp(b-mx))
}
func softmax(a []float64) []float64 {
	lse := logSumExp(a)
	out := make([]float64, len(a))
	var total float64
	for i, v := range a {
		out[i] = math.Exp(v - lse)
		total += out[i]
	}
	for i := range out {
		out[i] /= total
	}
	return out
}
func median(a []float64) float64 {
	v := slices.Clone(a)
	slices.Sort(v)
	m := len(v) / 2
	if len(v)%2 == 1 {
		return v[m]
	}
	return .5 * (v[m-1] + v[m])
}

func scorePL(coefs [][]float64, shared []float64, order []int) []float64 {
	rows := append(append([][]float64(nil), coefs...), shared)
	out := make([]float64, len(rows))
	seen := make([]bool, 355)
	for _, z := range order {
		seen[z] = true
	}
	for i, row := range rows {
		var unobserved []float64
		for z, v := range row {
			if !seen[z] {
				unobserved = append(unobserved, v)
			}
		}
		outside := math.Inf(-1)
		if len(unobserved) > 0 {
			outside = logSumExp(unobserved)
		}
		suffix := math.Inf(-1)
		for j := len(order) - 1; j >= 0; j-- {
			chosen := row[order[j]]
			suffix = logAdd(suffix, chosen)
			out[i] -= logAdd(suffix, outside) - chosen
		}
		out[i] /= float64(len(order))
	}
	return out
}

func radial(a []float64, radius float64) []float64 {
	r := math.Max(radius, 1e-6)
	var sq float64
	for _, x := range a {
		sq += (x / r) * (x / r)
	}
	den := math.Sqrt(1 + .65*sq/float64(len(a)))
	out := make([]float64, len(a))
	for i, x := range a {
		out[i] = 1.35 * (x / r) / den
	}
	return out
}
func scorePV(pv *v6Tensor, rows [][]float64) (m, c []float64) {
	k := len(rows)
	var q1, q3 [][]float64
	if pv.fields["Q"] != nil {
		q1, q3 = pv.mat("Q"), pv.mat("Q")
	} else {
		q1, q3 = pv.mat("Q1"), pv.mat("Q3")
	}
	ts := make([][]float64, k)
	for i, row := range rows {
		z := transform(row, pv.vec("mu0"), pv.vec("sc"))
		if pv.num("damp_c") > 0 {
			u := pv.vec("u_cot")
			projection := dot(z, u) * pv.num("damp_c")
			for j := range z {
				z[j] -= projection * u[j]
			}
		}
		h1, h3 := project(z, q1), project(z, q3)
		raw1, raw3 := project(h1, pv.mat("W1")), project(h3, pv.mat("W3"))
		for j := range raw1 {
			raw1[j] += pv.vec("b1")[j]
			raw3[j] += pv.vec("b3")[j]
		}
		t1, t3 := radial(raw1, pv.num("r1")), radial(raw3, pv.num("r3"))
		w := .30
		switch k {
		case 1:
			w = .72
		case 2:
			w = .5
		}
		ts[i] = make([]float64, len(t1))
		for j := range t1 {
			ts[i][j] = w*t1[j] + (1-w)*t3[j]
		}
	}
	m, c = make([]float64, len(ts[0])), make([]float64, len(ts[0]))
	for j := range m {
		v, th := make([]float64, k), make([]float64, k)
		for i := range k {
			v[i] = ts[i][j]
			th[i] = math.Tanh(v[i])
		}
		m[j] = mean(v)
		if k >= 3 {
			m[j] = .65*m[j] + .35*median(v)
		}
		discount := .6
		if k >= 3 {
			discount = .85
		}
		if k == 1 {
			c[j] = th[0]
		} else {
			dev := deviation(th)
			c[j] = mean(th) * math.Max(.25, 1-discount*dev*dev)
		}
	}
	return m, c
}

func splineValue(s *v6Tensor, x float64) float64 {
	y, dy := s.vec("y"), s.vec("dy")
	mx := s.num("x_max")
	if x >= mx {
		return y[len(y)-1] + dy[len(dy)-1]*(x-mx)
	}
	h := mx / float64(len(y)-1)
	pos := math.Max(x, 0) / h
	k := min(int(math.Floor(pos)), len(y)-2)
	t := pos - float64(k)
	t2, t3 := t*t, t*t*t
	return (2*t3-3*t2+1)*y[k] + (t3-2*t2+t)*h*dy[k] + (-2*t3+3*t2)*y[k+1] + (t3-t2)*h*dy[k+1]
}

func scoreVMF(vm, spline *v6Tensor, rows [][]float64) (coh, ring, centAll, centSelf []float64) {
	k := len(rows)
	kap := vm.vec("kappa_c")
	m, r := len(kap), int(vm.num("r"))
	mu := reshape(vm.vec("M_unit_base"), m, r)
	var projected, units [][]float64
	for _, row := range rows {
		z := project(transform(row, vm.vec("mu0"), vm.vec("sc")), vm.mat("P_proj"))
		for i := range z {
			z[i] -= vm.vec("offset_sub")[i]
		}
		projected = append(projected, z)
		units = append(units, normalize(slices.Clone(z)))
	}
	su, zbar := columnSum(units), normalize(columnMean(projected))
	suNorm := math.Sqrt(dot(su, su))
	med := median(kap)
	llc, lls, llu0, noNorm := make([]float64, m), make([]float64, m), make([]float64, m), make([]float64, m)
	ring = make([]float64, m)
	for j := range m {
		rho, rhos := vm.vec("rho_c")[j], vm.vec("rho_sib")[j]
		rhoring := math.Min(rhos, .52*rho)
		var normB, normS, normR float64
		for d := range r {
			q := kap[j] * su[d]
			b, s, rr := mu[j][d]*rho+q, mu[j][d]*rhos+q, mu[j][d]*rhoring+q
			normB += b * b
			normS += s * s
			normR += rr * rr
		}
		logNorm := -splineValue(spline, kap[j])
		noNorm[j] = splineValue(spline, math.Sqrt(normB)) - splineValue(spline, rho)
		llc[j] = float64(k)*logNorm + noNorm[j]
		lls[j] = float64(k)*logNorm + splineValue(spline, math.Sqrt(normS)) - splineValue(spline, rhos)
		ku := math.Min(kap[j], med*1.25)
		llu0[j] = -float64(k)*splineValue(spline, ku) + splineValue(spline, suNorm*ku)
		ring[j] = noNorm[j] - logAdd(math.Log(.28)+splineValue(spline, suNorm*kap[j]), math.Log(.72)+splineValue(spline, math.Sqrt(normR))-splineValue(spline, rhoring))
	}
	unknown := logAdd(math.Log(.2/float64(m))+logSumExp(llu0), math.Log(.8/float64(m))+logSumExp(lls))
	coh = make([]float64, m)
	for j := range m {
		coh[j] = llc[j] - unknown
	}
	est := vm.obj("open_est")
	lc, lh := make([]float64, m), make([]float64, m)
	for j := range m {
		ko, ln, kh, lnh := est.vec("kap1")[j], est.vec("ln1")[j], est.vec("kh1")[j], est.vec("lnh1")[j]
		if k >= 3 {
			ko, ln, kh, lnh = est.vec("kap3")[j], est.vec("ln3")[j], est.vec("kh3")[j], est.vec("lnh3")[j]
		} else if k == 2 {
			ko = .5 * (ko + est.vec("kap3")[j])
			kh = .5 * (kh + est.vec("kh3")[j])
			ln, lnh = splineValue(spline, ko), splineValue(spline, kh)
		}
		cos := dot(mu[j], zbar)
		lc[j], lh[j] = ko*cos-ln, kh*cos-lnh
	}
	uMix := logAdd(math.Log(.30), math.Log(.70/float64(m))+logSumExp(lh))
	centAll, centSelf = make([]float64, m), make([]float64, m)
	for j := range m {
		centAll[j] = lc[j] - uMix
		centSelf[j] = lc[j] - logAdd(math.Log(.30), math.Log(.70)+lh[j])
	}
	return coh, ring, centAll, centSelf
}

func scoreKRR(kr *v6Tensor, rows [][]float64, m int) []float64 {
	nlm := int(kr.num("n_lm"))
	ar, al := reshape(kr.vec("alpha_rbf"), nlm, m), reshape(kr.vec("alpha_lap"), nlm, m)
	out := make([]float64, m)
	for _, row := range rows {
		z := project(transform(row, kr.vec("mu"), kr.vec("sd")), kr.mat("P_krr"))
		rbf, lap := make([]float64, nlm), make([]float64, nlm)
		zn := dot(z, z)
		for j, lm := range kr.mat("Z_lm") {
			dist := math.Max(zn+dot(lm, lm)-2*dot(z, lm), 0) / kr.num("bw")
			rbf[j], lap[j] = math.Exp(-dist), math.Exp(-math.Sqrt(dist))
		}
		var er, el float64
		for i := range nlm {
			for j := range nlm {
				er += rbf[i] * kr.mat("H_rbf")[i][j] * rbf[j]
				el += lap[i] * kr.mat("H_lap")[i][j] * lap[j]
			}
		}
		vr, vl := math.Sqrt(math.Max(1-er, 0)+.08), math.Sqrt(math.Max(1-el, 0)+.08)
		for j := range m {
			var fr, fl float64
			for i := range nlm {
				fr += rbf[i] * ar[i][j]
				fl += lap[i] * al[i][j]
			}
			out[j] += (.45*fr/vr + .55*fl/vl) / float64(len(rows))
		}
	}
	return out
}

func sparseScore(events [][]sparseEvent, pair *v6Tensor, midKey string) float64 {
	weights := make(map[int]float64, len(pair.vec("wi")))
	for i, x := range pair.vec("wi") {
		weights[int(x)] = pair.vec("wv")[i]
	}
	var sum float64
	for _, row := range events {
		for _, x := range row {
			sum += x.value * weights[x.index]
		}
	}
	if len(weights) == 0 {
		return 0
	}
	return sum/float64(len(events)) - pair.num(midKey)
}

type v6Packet struct {
	known, conditional, raw []float64
	unknown                 float64
}

func scoreV6(sequences [][]int, bank *v6Tensor) v6Packet {
	sequences = append([][]int(nil), sequences...)
	sort.Slice(sequences, func(i, j int) bool { return slices.Compare(sequences[i], sequences[j]) < 0 })
	k, m := len(sequences), int(bank.num("M"))
	pvs, vmfs := bank.obj("pvs").items, bank.obj("vmfs").items
	views := make([][][]float64, 5)
	vmViews := make([][][]float64, 6)
	var cdfs, geoms, markovs, freqs, taboos, grammars, krrs [][]float64
	var events [][]sparseEvent
	plSum := make([]float64, m+1)
	coefs := reshape(bank.vec("rv_coefs"), m, 355)
	for _, a := range sequences {
		h, pl, dyn := extractModelFree(a)
		freq, geom, markov, chunk := extractFrequency(a), extractGeometry(a), extractMarkov(a), extractChunks(a)
		ar := extractAR(a, bank.vec("ar_b0"), bank.vec("ar_a0"))
		cdf, lex, orders := extractWindowedChoice(a, bank.vec("hazard"))
		for _, order := range orders {
			sc := scorePL(coefs, bank.vec("rv_shared"), order)
			for i, v := range sc {
				plSum[i] += v / float64(len(orders))
			}
		}
		vs := [][]float64{cdf[:195], concat(lex, cdf[96:195], freq), ar, concat(markov, chunk), concat(cdf, dyn, geom, pl)}
		for i, v := range vs {
			views[i] = append(views[i], v)
		}
		vv := [][]float64{ar, selectColumns(cdf, stableCDFColumns), concat(dyn, geom), concat(cdf, pl, h), lex, concat(markov, chunk[355:])}
		for i, v := range vv {
			vmViews[i] = append(vmViews[i], v)
		}
		krrs = append(krrs, concat(ar[:1088], markov, cdf, geom))
		cdfs = append(cdfs, cdf)
		geoms = append(geoms, geom)
		markovs = append(markovs, markov)
		freqs = append(freqs, freq)
		taboos = append(taboos, extractTaboo(a))
		grammars = append(grammars, extractGrammar(a))
		events = append(events, extractSparseEvents(a))
	}
	ms, cs := make([][]float64, 5), make([][]float64, 5)
	for i := range 5 {
		ms[i], cs[i] = scorePV(pvs[i], views[i])
	}
	kr := scoreKRR(bank.obj("kr_mm"), krrs, m)
	krZ := make([]float64, m)
	med, sd := median(kr), math.Max(deviation(kr), .12)
	for i := range kr {
		krZ[i] = (kr[i] - med) / sd
	}
	coh, ring, centAll, centSelf := make([]float64, m), make([]float64, m), make([]float64, m), make([]float64, m)
	for i, w := range []float64{.22, .15, .15, .15, .16, .17} {
		vm := vmfs[i]
		spline := bank.obj("psi_splines").obj(strconv.Itoa(int(vm.num("r"))))
		c, r, ca, cs := scoreVMF(vm, spline, vmViews[i])
		for j := range m {
			coh[j] += w * c[j]
			ring[j] += w * r[j]
			centAll[j] += w * ca[j]
			centSelf[j] += w * cs[j]
		}
	}
	rVMF := make([]float64, m)
	for i := range rVMF {
		rVMF[i] = .38 * coh[i]
	}
	q0 := softmax(rVMF)
	sb := bank.obj("sref_b4")
	covered := map[[2]int]bool{}
	for _, p := range sb.obj("pairs").items {
		covered[[2]int{int(p.num("a")), int(p.num("b"))}] = true
	}
	ref := bank.obj("ref_et")
	zc, zg := transform(columnMean(cdfs), ref.vec("mu_c"), ref.vec("sc_c")), transform(columnMean(geoms), ref.vec("mu_g"), ref.vec("sc_g"))
	zsub, zmg := selectColumns(zc, subliminalColumns), concat(selectColumns(zc, macroColumns), zg)
	for _, p := range ref.obj("pairs").items {
		a, b := int(p.num("a")), int(p.num("b"))
		if covered[[2]int{a, b}] || q0[a]+q0[b] < .01 {
			continue
		}
		s1, s2 := 0.0, 0.0
		for j, x := range zsub {
			s1 += (x - p.vec("m1")[j]) * p.vec("w1")[j]
		}
		s1 = .55*s1 + .45*sparseScore(events, p, "emid")
		for j, x := range zmg {
			s2 += (x - p.vec("m2")[j]) * p.vec("w2")[j]
		}
		var lla, llb float64
		for j, x := range []float64{s1, s2} {
			variance := p.vec("var2")[j] / float64(k)
			lla -= .5 * (x - p.vec("mu_a")[j]) * (x - p.vec("mu_a")[j]) / variance
			llb -= .5 * (x - p.vec("mu_b")[j]) * (x - p.vec("mu_b")[j]) / variance
		}
		lam := min(max(.65*p.num("rel")*(lla-llb), -6), 6)
		rVMF[a] += q0[b] * lam
		rVMF[b] -= q0[a] * lam
	}
	// The pinned v6 bank uses six native blocks. No legacy bank branch or
	// alternate scoring engine is retained.
	blk := make([][][]float64, 6)
	for i := range k {
		blk[0] = append(blk[0], cdfs[i][:96])
		blk[1] = append(blk[1], selectColumns(cdfs[i], stableCDFColumns))
		blk[2] = append(blk[2], markovs[i][355:1497])
		blk[3] = append(blk[3], concat(markovs[i], freqs[i]))
		blk[4] = append(blk[4], taboos[i])
		blk[5] = append(blk[5], grammars[i])
	}
	zbars := make([][]float64, 6)
	for i, scaler := range sb.obj("scalers").items {
		var rows [][]float64
		for _, row := range blk[i] {
			z := transform(row, scaler.vec("mu"), scaler.vec("sc"))
			rc := int(scaler.num("rc"))
			if rc > 0 {
				basis := reshape(scaler.vec("uc"), rc, len(z))
				coeff := project(z, basis)
				for j := range z {
					for r := range rc {
						z[j] -= coeff[r] * scaler.vec("dmp")[r] * basis[r][j]
					}
				}
			}
			rows = append(rows, z)
		}
		zbars[i] = columnMean(rows)
	}
	sib := make([][]float64, m)
	for i := range sib {
		sib[i] = make([]float64, m)
	}
	gain := float64(k) / (1 + float64(k-1)*.12)
	for _, p := range sb.obj("pairs").items {
		sum := sparseScore(events, p, "emid_s") + p.num("bias")
		for i, z := range zbars {
			for j, x := range z {
				sum += (x - p.obj("mids").items[i].vector[j]) * p.obj("ws").items[i].vector[j]
			}
		}
		a, b := int(p.num("a")), int(p.num("b"))
		v := min(max(p.num("rel")*gain*sum, -9.5), 9.5)
		sib[a][b], sib[b][a] = v, -v
	}
	theta := bank.vec("theta_1")
	tau := bank.num("tau_1")
	if k >= 3 {
		theta = bank.vec("theta_3")
		tau = bank.num("tau_3")
	} else if k == 2 {
		theta = make([]float64, len(theta))
		for i := range theta {
			theta[i] = .45*bank.vec("theta_1")[i] + .55*bank.vec("theta_3")[i]
		}
		tau = bank.num("tau_2")
	}
	logits := make([][]float64, m)
	for i := range logits {
		logits[i] = make([]float64, m)
	}
	pairIndex := 0
	mask := []float64{1, 1, 0, 0, 0, 0, 1, 1, 0, 0, 1, 1, 0}
	features := make(map[[2]int][]float64)
	for a := range m {
		for b := a + 1; b < m; b++ {
			f := make([]float64, 0, 13)
			for v := range 5 {
				f = append(f, ms[v][pairIndex], cs[v][pairIndex])
			}
			f = append(f, plSum[a]-plSum[b], rVMF[a]-rVMF[b], krZ[a]-krZ[b])
			features[[2]int{a, b}] = f
			score := dot(f, theta)
			logits[a][b], logits[b][a] = score, -score
			pairIndex++
		}
	}
	for _, p := range sb.obj("pairs").items {
		a, b := int(p.num("a")), int(p.num("b"))
		if p.num("rel") >= .70 {
			lo, hi := min(a, b), max(a, b)
			f := features[[2]int{lo, hi}]
			var debiased float64
			for i, x := range f {
				debiased += x * mask[i] * theta[i]
			}
			if a > b {
				debiased = -debiased
			}
			score := .25*debiased + 1.20*sib[a][b]
			logits[a][b], logits[b][a] = score, -score
		} else {
			logits[a][b] += sib[a][b]
			logits[b][a] -= sib[a][b]
		}
	}
	raw := make([]float64, m)
	for i, row := range logits {
		negative := make([]float64, m)
		for j, v := range row {
			negative[j] = -v
		}
		raw[i] = -tau * logSumExp(negative)
	}
	conditional := softmax(raw)
	top := 0
	for i, v := range raw {
		if v > raw[top] {
			top = i
		}
	}
	eff := vmfs[3].vec("eff_n")[top]
	size := eff / (eff + 4.5)
	tauRing, wKRR, krrFloor, centThreshold := .44*size, 1.30, .10, .54*size
	if k >= 3 {
		tauRing, wKRR, krrFloor, centThreshold = 1.06*size, 2.20, .12, 1.48*size
	} else if k == 2 {
		tauRing, wKRR, krrFloor, centThreshold = .75*size, 1.75, .11, 1.01*size
	}
	lbfCoh := math.Max(.76*(logSumExp(coh)-math.Log(float64(m))), -3.60)
	lbfRing := .85*(ring[top]-tauRing) + wKRR*(kr[top]-krrFloor)
	centLSE := logSumExp(centAll) - math.Log(float64(m))
	lbfCent := .45 * (.45*centLSE + .55*centSelf[top] - centThreshold)
	lbf := .44*lbfCoh + .44*lbfRing + .12*lbfCent
	unknown := math.Exp(-logAdd(0, lbf))
	known := make([]float64, m)
	pKnown := math.Exp(-logAdd(0, -lbf))
	var sum float64
	for i, q := range conditional {
		known[i] = pKnown * q
		sum += known[i]
	}
	sum += unknown
	for i := range known {
		known[i] /= sum
	}
	unknown /= sum
	return v6Packet{known: known, conditional: conditional, raw: raw, unknown: unknown}
}
