//go:build !unix

package session

import "time"

func childCPU() time.Duration { return -1 }
