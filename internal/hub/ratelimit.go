package hub

import (
	"golang.org/x/time/rate"
)

func newRateLimiter(perSec float64, burst int) *rate.Limiter {
	if perSec <= 0 || burst <= 0 {
		return rate.NewLimiter(rate.Inf, 0)
	}
	return rate.NewLimiter(rate.Limit(perSec), burst)
}
