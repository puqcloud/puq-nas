// SPDX-License-Identifier: GPL-3.0-or-later

package fancontrol

import (
	"math"
	"time"
)

// RuleSmoother maintains a rolling FIFO average window for one rule.
type RuleSmoother struct {
	samples []float64
}

// Push records a raw sample and returns the rolling average over at most windowSize samples.
func (s *RuleSmoother) Push(val float64, windowSize int) float64 {
	if windowSize <= 1 {
		s.samples = []float64{val}
		return val
	}
	s.samples = append(s.samples, val)
	if len(s.samples) > windowSize {
		s.samples = s.samples[len(s.samples)-windowSize:]
	}
	var sum float64
	for _, v := range s.samples {
		sum += v
	}
	return sum / float64(len(s.samples))
}

// ZoneAcousticSmoother implements Deadband -> Asymmetric Hold-Down -> Slew-Rate Limiting.
type ZoneAcousticSmoother struct {
	initialized   bool
	heldTargetPWM int
	holdUntil     time.Time
	appliedPWM    int
	ruleSmoothers map[string]*RuleSmoother
}

// NewZoneAcousticSmoother creates an empty ZoneAcousticSmoother.
func NewZoneAcousticSmoother() *ZoneAcousticSmoother {
	return &ZoneAcousticSmoother{
		ruleSmoothers: make(map[string]*RuleSmoother),
	}
}

// SmoothRule computes the rolling average for ruleID.
func (z *ZoneAcousticSmoother) SmoothRule(ruleID string, rawVal float64, windowSize int) float64 {
	rs := z.ruleSmoothers[ruleID]
	if rs == nil {
		rs = &RuleSmoother{}
		z.ruleSmoothers[ruleID] = rs
	}
	return rs.Push(rawVal, windowSize)
}

// Step advances Deadband, Hold-Down, and Slew-Rate Limiting for one control tick.
func (z *ZoneAcousticSmoother) Step(rawTargetPWM, minPWM, maxPWM, minStepPct, holdDownSec, rampUp, rampDown int, now time.Time) (appliedPWM, heldTargetPWM, holdRemainingSec int) {
	rawTargetPWM = clampPWM(rawTargetPWM)
	if rawTargetPWM < minPWM {
		rawTargetPWM = minPWM
	}
	if rawTargetPWM > maxPWM {
		rawTargetPWM = maxPWM
	}

	if !z.initialized {
		z.initialized = true
		z.heldTargetPWM = rawTargetPWM
		z.appliedPWM = rawTargetPWM
		if holdDownSec > 0 {
			z.holdUntil = now.Add(time.Duration(holdDownSec) * time.Second)
		}
		return z.appliedPWM, z.heldTargetPWM, 0
	}

	// 1. Deadband filter (ignore tiny fluctuations unless hitting floor/ceiling).
	if minStepPct > 0 && rawTargetPWM != minPWM && rawTargetPWM != maxPWM {
		if math.Abs(float64(rawTargetPWM-z.heldTargetPWM)) < float64(minStepPct) {
			rawTargetPWM = z.heldTargetPWM
		}
	}

	// 2. Asymmetric Hold-Down: ramp up immediately on higher target; hold before dropping.
	if rawTargetPWM > z.heldTargetPWM {
		z.heldTargetPWM = rawTargetPWM
		z.holdUntil = now.Add(time.Duration(holdDownSec) * time.Second)
	} else if rawTargetPWM < z.heldTargetPWM {
		if holdDownSec <= 0 || !now.Before(z.holdUntil) {
			z.heldTargetPWM = rawTargetPWM
			// Reset short hold window for next downward step to avoid sawtooth hunting.
			if holdDownSec > 0 {
				stepHold := holdDownSec / 4
				if stepHold < 4 {
					stepHold = 4
				}
				z.holdUntil = now.Add(time.Duration(stepHold) * time.Second)
			}
		}
	} else {
		// Target matches heldTarget: if above floor, keep hold timer fresh when load is steady.
		if rawTargetPWM > minPWM && holdDownSec > 0 && now.After(z.holdUntil) {
			z.holdUntil = now
		}
	}

	if now.Before(z.holdUntil) && rawTargetPWM < z.heldTargetPWM {
		holdRemainingSec = int(math.Ceil(z.holdUntil.Sub(now).Seconds()))
	}

	// 3. Slew-Rate Limiter (max % change per tick).
	if z.appliedPWM < z.heldTargetPWM {
		if rampUp <= 0 || z.heldTargetPWM-z.appliedPWM <= rampUp {
			z.appliedPWM = z.heldTargetPWM
		} else {
			z.appliedPWM += rampUp
		}
	} else if z.appliedPWM > z.heldTargetPWM {
		if rampDown <= 0 || z.appliedPWM-z.heldTargetPWM <= rampDown {
			z.appliedPWM = z.heldTargetPWM
		} else {
			z.appliedPWM -= rampDown
		}
	}

	return z.appliedPWM, z.heldTargetPWM, holdRemainingSec
}

// Reset clears smoother state (e.g. after Fail-Safe recovery or config reload).
func (z *ZoneAcousticSmoother) Reset() {
	z.initialized = false
	z.holdUntil = time.Time{}
	z.ruleSmoothers = make(map[string]*RuleSmoother)
}
