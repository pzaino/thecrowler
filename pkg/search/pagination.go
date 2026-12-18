package search

import "fmt"

// Object-level pagination policy shared by object queries (web objects,
// network information and HTTP information). Object payloads can be large, so
// defaults and maximum page sizes are deliberately conservative.
const (
	DefaultObjectPageLimit = 10
	MaxObjectPageLimit     = 100
)

// NormalizeObjectPageOptions validates and normalizes object-query pagination
// options. Limit zero (including an omitted limit) selects the bounded default;
// offsets are zero-based. Negative values and limits above the object-query
// maximum are rejected before any database query is executed.
func NormalizeObjectPageOptions(opts FunctionOptions) (FunctionOptions, error) {
	if opts.Offset < 0 {
		return FunctionOptions{}, fmt.Errorf("offset must be non-negative")
	}
	if opts.Limit < 0 {
		return FunctionOptions{}, fmt.Errorf("limit must be between 1 and %d", MaxObjectPageLimit)
	}
	if opts.Limit == 0 {
		opts.Limit = DefaultObjectPageLimit
	}
	if opts.Limit > MaxObjectPageLimit {
		return FunctionOptions{}, fmt.Errorf("limit must be between 1 and %d", MaxObjectPageLimit)
	}
	return opts, nil
}

func requestedObjectPageOptions(requested []FunctionOptions) (FunctionOptions, error) {
	var opts FunctionOptions
	if len(requested) > 0 {
		opts = requested[0]
	}
	return NormalizeObjectPageOptions(opts)
}
