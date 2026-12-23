package httpapi

import (
	"net/http"
	"reflect"
	"strconv"
)

func operatorPageLimit(w http.ResponseWriter, r *http.Request, max int) (int, bool) {
	limit := min(50, max)
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, e := strconv.Atoi(raw)
		if e != nil || n < 1 || n > max {
			writeError(w, r, 400, "invalid_request", "Limit must be between 1 and "+strconv.Itoa(max)+".")
			return 0, false
		}
		limit = n
	}
	return limit, true
}

// expectedHTTPErrorOnly maps an expected public response only when the
// complete, bounded unwrap tree contains no independent operational cause.
// Unknown, cyclic, typed-nil, or truncated errors stay on the 503 path.
func expectedHTTPErrorOnly(err error, expected ...error) (matched bool) {
	defer func() {
		if recover() != nil {
			matched = false
		}
	}()
	ancestors := make(map[error]struct{}, 8)
	visited := 0
	var visit func(error) bool
	visit = func(current error) bool {
		if current == nil {
			return false
		}
		value := reflect.ValueOf(current)
		switch value.Kind() {
		case reflect.Chan, reflect.Func, reflect.Interface, reflect.Map, reflect.Pointer, reflect.Slice:
			if value.IsNil() {
				return false
			}
		}
		if value.Comparable() {
			if _, exists := ancestors[current]; exists {
				return false
			}
			ancestors[current] = struct{}{}
			defer delete(ancestors, current)
		}
		visited++
		if visited > 8 {
			return false
		}
		for _, sentinel := range expected {
			if sameHTTPError(current, sentinel) {
				return true
			}
		}
		if joined, ok := current.(interface{ Unwrap() []error }); ok {
			children := joined.Unwrap()
			if len(children) == 0 {
				return false
			}
			for _, child := range children {
				if !visit(child) {
					return false
				}
			}
			return true
		}
		if wrapped, ok := current.(interface{ Unwrap() error }); ok {
			return visit(wrapped.Unwrap())
		}
		return false
	}
	return visit(err)
}

func sameHTTPError(current, sentinel error) bool {
	if current == nil || sentinel == nil {
		return current == nil && sentinel == nil
	}
	left, right := reflect.ValueOf(current), reflect.ValueOf(sentinel)
	return left.Type() == right.Type() && left.Comparable() && left.Interface() == right.Interface()
}
