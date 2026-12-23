package search

import (
	"errors"
	"fmt"
	"math"
)

// DefaultObjectPageLimit is the bounded default page size shared by ordinary
// object and collection searches. There is intentionally no arbitrary maximum:
// clients may explicitly request larger pages when their resources allow it.
const DefaultObjectPageLimit = 10

// ErrInvalidPagination identifies client-supplied pagination values that
// cannot be represented safely by the API and database parameters.
var ErrInvalidPagination = errors.New("invalid pagination")

// PageOverride carries structured API pagination parameters. The Set fields
// distinguish an omitted parameter from an explicitly supplied zero value so
// explicit API parameters can take precedence over embedded dorking modifiers.
// LookAhead opts an internal caller into fetching one additional database row
// for pagination continuation detection. Ordinary search callers leave it false
// and receive a cursor bounded by the effective requested limit.
type PageOverride struct {
	Limit     int
	Offset    int
	LimitSet  bool
	OffsetSet bool
	LookAhead bool
}

// NormalizeObjectPageOptions validates and normalizes object-query pagination
// options. Limit zero (including an omitted limit) selects the bounded default;
// offsets are zero-based. Negative values are rejected before any database
// query is executed. The only upper bound is the signed integer range required
// to calculate the limit-plus-one look-ahead and the next offset without
// overflowing.
func NormalizeObjectPageOptions(opts FunctionOptions) (FunctionOptions, error) {
	if opts.Offset < 0 {
		return FunctionOptions{}, invalidPagination("offset must be non-negative")
	}
	if opts.Limit < 0 {
		return FunctionOptions{}, invalidPagination("limit must be non-negative")
	}
	if opts.Limit == 0 {
		opts.Limit = DefaultObjectPageLimit
	}
	if opts.Limit > math.MaxInt-1 {
		return FunctionOptions{}, invalidPagination("limit exceeds maximum representable value %d", math.MaxInt-1)
	}
	if opts.Offset > math.MaxInt-opts.Limit {
		return FunctionOptions{}, invalidPagination("offset plus limit exceeds maximum representable value %d", math.MaxInt)
	}
	return opts, nil
}

// ApplyPageOverride applies explicit pagination parameters on top of values
// already obtained from a search expression (or the parser defaults), then
// normalizes the effective options. Explicit API parameters always win for the
// parameter that was supplied.
func ApplyPageOverride(limit, offset int, override PageOverride) (int, int, error) {
	if override.LimitSet {
		if override.Limit < 0 {
			return 0, 0, invalidPagination("limit must be non-negative")
		}
		limit = override.Limit
	}
	if override.OffsetSet {
		if override.Offset < 0 {
			return 0, 0, invalidPagination("offset must be non-negative")
		}
		offset = override.Offset
	}
	opts, err := NormalizeObjectPageOptions(FunctionOptions{Limit: limit, Offset: offset})
	if err != nil {
		return 0, 0, err
	}
	return opts.Limit, opts.Offset, nil
}

func requestedObjectPageOptions(requested []FunctionOptions) (FunctionOptions, error) {
	var opts FunctionOptions
	if len(requested) > 0 {
		opts = requested[0]
	}
	return NormalizeObjectPageOptions(opts)
}

// IncrementPageLimit safely computes the limit-plus-one look-ahead value.
func IncrementPageLimit(limit int) (int, error) {
	if limit < 0 {
		return 0, invalidPagination("limit must be non-negative")
	}
	if limit > math.MaxInt-1 {
		return 0, invalidPagination("limit exceeds maximum representable value %d", math.MaxInt-1)
	}
	return limit + 1, nil
}

// NextPageOffset safely computes offset + count for continuation metadata.
func NextPageOffset(offset, count int) (int, error) {
	if offset < 0 || count < 0 {
		return 0, invalidPagination("offset and count must be non-negative")
	}
	if offset > math.MaxInt-count {
		return 0, invalidPagination("next offset exceeds maximum representable value %d", math.MaxInt)
	}
	return offset + count, nil
}

func invalidPagination(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidPagination, fmt.Sprintf(format, args...))
}
