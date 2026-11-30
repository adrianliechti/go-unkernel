// SPDX-License-Identifier: GPL-2.0-or-later
// AArch64 semantics adapted from unkernel, Copyright (C) 2026 Pooya Parsa.
//go:build amd64 || arm64

package a64

import "strings"

func (s *Interpreter) shiftLane(op string, w, nw uint32, x, y, old uint64) (uint64, bool) {
	var k int
	var signedInput, round, saturate, unsignedResult, accumulate bool
	switch op {
	case "SHL", "SLI", "SSHLL", "USHLL", "SXTL", "UXTL", "SHLL", "SHLL2", "SQSHLU", "SQSHL", "UQSHL", "SRSHL", "URSHL", "SSHL", "USHL", "SQRSHL", "UQRSHL":
		k = int(y)
		signedInput = op[0] == 'S' && op != "SHL" && op != "SLI" && !strings.HasPrefix(op, "SHLL")
		if op == "SHLL" || op == "SHLL2" {
			k = int(nw)
		}
		// Variable shifts use the signed low byte of the shift lane.
		if strings.HasSuffix(op, "SHL") && len(op) > 3 {
			k = int(int8(y))
		}
		saturate = strings.Contains(op, "Q")
		round = strings.Contains(op, "R")
		unsignedResult = op == "SQSHLU" || op[0] == 'U'
	case "SSHR", "USHR", "SRSHR", "URSHR", "SSRA", "USRA", "SRSRA", "URSRA", "SRI", "SHRN", "RSHRN", "SQSHRN", "UQSHRN", "SQSHRUN", "SQRSHRN", "UQRSHRN", "SQRSHRUN":
		k = -int(y)
		signedInput = op[0] == 'S' && op != "SRI" && op != "SHRN"
		saturate = strings.Contains(op, "Q")
		round = strings.HasPrefix(op, "SR") && op != "SRI" || strings.HasPrefix(op, "UR") || strings.HasPrefix(op, "R") || strings.Contains(op, "QR")
		unsignedResult = op[0] == 'U' || strings.HasSuffix(op, "RUN")
		accumulate = strings.HasSuffix(op, "RA")
	case "URECPE", "URSQRTE":
		if op == "URECPE" {
			if x < 1<<31 {
				return 0xffffffff, true
			}
			return uint64(recipEstimate(int(x>>23))) << 23, true
		}
		if x < 1<<30 {
			return 0xffffffff, true
		}
		return uint64(rsqrtEstimate(int(x>>23))) << 23, true
	default:
		return 0, false
	}
	if op == "SLI" {
		return old&mask(uint32(k)) | x<<k, true
	}
	if op == "SRI" {
		return old&^mask(w-uint32(-k)) | x>>(-k), true
	}
	a := signed(x, nw)
	var v uint64
	if k < 0 {
		dist := uint32(-k)
		if signedInput {
			v = uint64(a >> dist)
		} else {
			v = x >> dist
		}
		if round && dist > nw {
			v = 0
		}
		if round && dist <= nw {
			v += (x >> (dist - 1)) & 1
		}
	} else {
		if signedInput {
			x = uint64(a)
		}
		v = x << k
		if saturate && x != 0 {
			if unsignedResult {
				if signedInput && a < 0 {
					s.r.fpsr |= 1 << 27
					return 0, true
				}
				if k >= int(w) || x > mask(w)>>k {
					s.r.fpsr |= 1 << 27
					return mask(w), true
				}
			} else if k >= int(w) || signed(v, w)>>k != a {
				s.r.fpsr |= 1 << 27
				if a < 0 {
					return 1 << (w - 1), true
				}
				return mask(w - 1), true
			}
		}
	}
	if saturate && k < 0 {
		if unsignedResult {
			if signedInput && int64(v) < 0 {
				s.r.fpsr |= 1 << 27
				v = 0
			} else {
				v = s.satUnsigned(v, w)
			}
		} else {
			v = s.satSigned(int64(v), w)
		}
	}
	if accumulate {
		v += old
	}
	return v, true
}

func recipEstimate(x int) int { return (((1 << 19) / (2*x + 1)) + 1) >> 1 }
func rsqrtEstimate(x int) int {
	if x < 256 {
		x = 2*x + 1
	} else {
		x = (x&^1 + 1) * 2
	}
	b := 512
	for x*(b+1)*(b+1) < 1<<28 {
		b++
	}
	return (b + 1) / 2
}
