package outboundcompose

import "time"

// Single authoritative compose clocks (Invariant I5: 0 online retries,
// direct context cancellation on deadline expiry).
const (
	DefaultIMDeadline    = 10 * time.Second
	MaxIMDeadline        = 12 * time.Second
	DefaultDocDeadline   = 30 * time.Second
	DefaultInboxDeadline = 30 * time.Second
)
