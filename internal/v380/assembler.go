package v380

import "fmt"

type fragmentAssembly struct {
	total uint16
	next  uint16
	data  []byte
}

type fragmentAssembler struct {
	byType map[byte]*fragmentAssembly
}

func newFragmentAssembler() *fragmentAssembler {
	return &fragmentAssembler{byType: make(map[byte]*fragmentAssembly)}
}

// push requires in-order fragments. A missing, duplicate, or out-of-order piece
// invalidates that frame instead of silently concatenating corrupt bytes.
func (a *fragmentAssembler) push(h FragmentHeader, payload []byte) ([]byte, bool, error) {
	if len(payload) != int(h.Length) {
		return nil, false, fmt.Errorf("fragment payload length mismatch: header=%d actual=%d", h.Length, len(payload))
	}
	state := a.byType[h.Type]
	if h.Index == 0 {
		initialCap := int(h.Total) * len(payload)
		if initialCap > 64*1024 {
			initialCap = 64 * 1024
		}
		state = &fragmentAssembly{total: h.Total, next: 0, data: make([]byte, 0, initialCap)}
		a.byType[h.Type] = state
	}
	if state == nil {
		return nil, false, nil
	}
	if state.total != h.Total || state.next != h.Index {
		delete(a.byType, h.Type)
		return nil, false, fmt.Errorf("fragment sequence reset for type 0x%02x: got %d/%d, expected %d/%d", h.Type, h.Index, h.Total, state.next, state.total)
	}
	if len(state.data)+len(payload) > 32*1024*1024 {
		delete(a.byType, h.Type)
		return nil, false, fmt.Errorf("assembled frame exceeds 32 MiB limit")
	}
	state.data = append(state.data, payload...)
	state.next++
	if state.next != state.total {
		return nil, false, nil
	}
	out := append([]byte(nil), state.data...)
	delete(a.byType, h.Type)
	return out, true, nil
}
