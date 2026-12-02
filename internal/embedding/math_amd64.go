//go:build goexperiment.simd && amd64

package embedding

import "simd/archsimd"

// hasAVX2FMA is read once: the kernel below needs both 256-bit lanes and
// fused multiply-add.
var hasAVX2FMA = archsimd.X86.AVX2() && archsimd.X86.FMA()

// cosineSums widens coordinates before multiplying so finite float32 values
// cannot overflow or underflow when squared. It accumulates in four float64
// lanes and reduces them once. The tail goes through the scalar kernel.
func cosineSums(a, b []float32) (dot, aa, bb float64) {
	if !hasAVX2FMA || len(a) < 4 {
		return cosineSumsScalar(a, b)
	}
	b = b[:len(a)]
	var vdot, vaa, vbb archsimd.Float64x4
	i := 0
	for ; i+4 <= len(a); i += 4 {
		va := archsimd.LoadFloat32x4(a[i : i+4]).ConvertToFloat64()
		vb := archsimd.LoadFloat32x4(b[i : i+4]).ConvertToFloat64()
		vdot = va.MulAdd(vb, vdot)
		vaa = va.MulAdd(va, vaa)
		vbb = vb.MulAdd(vb, vbb)
	}
	var ld, la, lb [4]float64
	vdot.StoreArray(&ld)
	vaa.StoreArray(&la)
	vbb.StoreArray(&lb)
	for lane := range ld {
		dot += ld[lane]
		aa += la[lane]
		bb += lb[lane]
	}
	td, ta, tb := cosineSumsScalar(a[i:], b[i:])
	return dot + td, aa + ta, bb + tb
}
