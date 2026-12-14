// Package sampling defines the polling defaults shared by the terminal and web clients.
package sampling

import "time"

const (
	Interval         = 5 * time.Second
	BackgroundGroups = 15 * time.Second
	Metadata         = 30 * time.Second
	Disk             = 30 * time.Second
)
