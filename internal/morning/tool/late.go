package tool

import "sync/atomic"

// Late holds a dependency assembled after tool registration; tools read it at call time and report unavailable until it is set.
type Late[T any] struct{ value atomic.Pointer[T] }

// Set binds the dependency once assembly creates it.
func (l *Late[T]) Set(value T) { l.value.Store(&value) }

// Get returns the bound dependency, if any.
func (l *Late[T]) Get() (T, bool) {
	if l == nil {
		var zero T
		return zero, false
	}
	if value := l.value.Load(); value != nil {
		return *value, true
	}
	var zero T
	return zero, false
}
