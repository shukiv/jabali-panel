package userops

import (
	"context"
	"encoding/json"
)

// recordingAgent records every agent call and returns retErr for all of them,
// except a method listed in failOn, which returns its own error.
type recordingAgent struct {
	calls  []recordedCall
	retErr error
	failOn map[string]error
}

type recordedCall struct {
	method string
	params any
}

func (r *recordingAgent) Call(_ context.Context, method string, params any) (json.RawMessage, error) {
	r.calls = append(r.calls, recordedCall{method: method, params: params})
	if err, ok := r.failOn[method]; ok {
		return json.RawMessage(`{}`), err
	}
	return json.RawMessage(`{}`), r.retErr
}
