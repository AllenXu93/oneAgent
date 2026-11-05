package engine

import (
	"fmt"
	"slices"
)

// Efforts is the one scale of reasoning effort across engines, weakest first. A
// driver declares the levels its CLI accepts in Capabilities.Efforts.
var Efforts = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

// ValidEffort reports whether effort is empty, meaning the CLI's default, or on the scale.
func ValidEffort(effort string) bool {
	return effort == "" || slices.Contains(Efforts, effort)
}

// MapEffort gives the level the driver's CLI runs at for a level on the unified scale.
// A level the CLI accepts is used as is. Otherwise it is the nearest accepted level
// below, or the nearest above when nothing is below. Off is the exception: asking to
// turn thinking off must never quietly turn it on, so a CLI that cannot is an error.
func MapEffort(d Driver, effort string) (string, error) {
	if effort == "" {
		return "", nil
	}
	i := slices.Index(Efforts, effort)
	if i < 0 {
		return "", fmt.Errorf("unsupported effort %q", effort)
	}
	accepted := d.Capabilities().Efforts
	if slices.Contains(accepted, effort) {
		return effort, nil
	}
	if effort == "off" {
		return "", fmt.Errorf("%w: %s cannot turn off thinking", ErrUnsupported, d.ID())
	}
	for j := i - 1; j >= 0; j-- {
		if slices.Contains(accepted, Efforts[j]) {
			return Efforts[j], nil
		}
	}
	for j := i + 1; j < len(Efforts); j++ {
		if slices.Contains(accepted, Efforts[j]) {
			return Efforts[j], nil
		}
	}
	return "", fmt.Errorf("%w: %s has no available effort level", ErrUnsupported, d.ID())
}
