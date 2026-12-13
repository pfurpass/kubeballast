package store

// Ring is a fixed-capacity circular buffer. When full, Push overwrites the
// oldest element. It is not safe for concurrent use; Store guards it.
type Ring[T any] struct {
	buf  []T
	head int // index of the next write
	n    int // number of valid elements
}

// NewRing allocates a ring with room for capacity elements (minimum 1).
func NewRing[T any](capacity int) *Ring[T] {
	return &Ring[T]{buf: make([]T, max(capacity, 1))}
}

// Push appends v, evicting the oldest element if the ring is full.
func (r *Ring[T]) Push(v T) {
	r.buf[r.head] = v
	r.head = (r.head + 1) % len(r.buf)
	if r.n < len(r.buf) {
		r.n++
	}
}

func (r *Ring[T]) Len() int { return r.n }
func (r *Ring[T]) Cap() int { return len(r.buf) }

// Last returns the newest element.
func (r *Ring[T]) Last() (T, bool) {
	if r.n == 0 {
		var zero T
		return zero, false
	}
	return r.buf[(r.head-1+len(r.buf))%len(r.buf)], true
}

// All yields elements from oldest to newest. Usable with range-over-func.
func (r *Ring[T]) All() func(yield func(T) bool) {
	return func(yield func(T) bool) {
		start := (r.head - r.n + len(r.buf)) % len(r.buf)
		for i := range r.n {
			if !yield(r.buf[(start+i)%len(r.buf)]) {
				return
			}
		}
	}
}
