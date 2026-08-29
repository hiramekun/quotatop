//go:build windows

package provider

import "context"

type unsupportedClaudePTYProbe struct{}

func newClaudePTYProbe(string) claudeUsageProbe {
	return unsupportedClaudePTYProbe{}
}

func (unsupportedClaudePTYProbe) Probe(context.Context) ([]byte, error) {
	return nil, ErrClaudePTYUnsupported
}
