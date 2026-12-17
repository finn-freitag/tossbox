package model

import "strings"

// Priority of a device. It decides which devices are stopped first when a
// node runs out of RAM (preemption). A device's priority is its own value,
// else its folder's default, else normal.
type Priority int

// Priority levels.
const (
	PriorityLow    Priority = 0
	PriorityNormal Priority = 1
	PriorityHigh   Priority = 2
	// PriorityCritical devices are never stopped automatically. Only
	// administrators may assign it.
	PriorityCritical Priority = 3
)

// Priorities in ascending order.
var Priorities = []Priority{PriorityLow, PriorityNormal, PriorityHigh, PriorityCritical}

// String is the API name of the priority.
func (p Priority) String() string {
	switch p {
	case PriorityLow:
		return "low"
	case PriorityHigh:
		return "high"
	case PriorityCritical:
		return "critical"
	}
	return "normal"
}

// ParsePriority parses an API name (case-insensitive).
func ParsePriority(s string) (Priority, bool) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "low":
		return PriorityLow, true
	case "normal":
		return PriorityNormal, true
	case "high":
		return PriorityHigh, true
	case "critical":
		return PriorityCritical, true
	}
	return PriorityNormal, false
}

// ResolvePriority returns the effective priority: the device's own value,
// else its folder's default, else normal. Nil means "not set".
func ResolvePriority(device, folder *Priority) Priority {
	switch {
	case device != nil:
		return *device
	case folder != nil:
		return *folder
	}
	return PriorityNormal
}

// MarshalJSON writes the API name.
func (p Priority) MarshalJSON() ([]byte, error) { return []byte(`"` + p.String() + `"`), nil }
