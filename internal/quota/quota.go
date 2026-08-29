package quota

import "time"

// Snapshot is the provider-neutral view rendered by quotatop.
// It intentionally contains no account identifiers or credentials.
type Snapshot struct {
	Provider  string    `json:"provider"`
	Plan      string    `json:"plan,omitempty"`
	Source    string    `json:"source"`
	UpdatedAt time.Time `json:"updated_at,omitempty"`
	Windows   []Window  `json:"windows,omitempty"`
	Error     string    `json:"error,omitempty"`
}

type Window struct {
	Name         string        `json:"name"`
	Used         float64       `json:"used_percent"`
	ResetsAt     time.Time     `json:"resets_at,omitempty"`
	Duration     time.Duration `json:"-"`
	DurationMins int64         `json:"duration_minutes,omitempty"`
}

func (w Window) Label() string {
	if w.Name != "" {
		return w.Name
	}

	d := w.Duration
	if d == 0 && w.DurationMins > 0 {
		d = time.Duration(w.DurationMins) * time.Minute
	}
	if d == 0 {
		return "quota"
	}
	if d%(24*time.Hour) == 0 {
		return durationNumber(d/(24*time.Hour)) + "d"
	}
	if d%time.Hour == 0 {
		return durationNumber(d/time.Hour) + "h"
	}
	return durationNumber(d/time.Minute) + "m"
}

func durationNumber(n time.Duration) string {
	// n is an integer count carried in a Duration for convenient arithmetic.
	return fmtInt64(int64(n))
}

func fmtInt64(n int64) string {
	if n == 0 {
		return "0"
	}
	var buf [20]byte
	i := len(buf)
	for n > 0 {
		i--
		buf[i] = byte('0' + n%10)
		n /= 10
	}
	return string(buf[i:])
}
