package lsp

import (
	"encoding/json"
	"fmt"
	"math"
	"strconv"
)

const jsonrpcVersion = "2.0"

var nullID = json.RawMessage("null")

type Message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	HasID   bool            `json:"-"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *ResponseError  `json:"error,omitempty"`
}

// DecodeError describes a complete frame that does not hold a usable message.
type DecodeError struct {
	// Code is the JSON-RPC error to reply with, or 0 for a broken response,
	// which must not be answered.
	Code int
	// ID is the id to reply to: null unless the body had a valid one.
	ID      json.RawMessage
	Message string
}

func (e *DecodeError) Error() string {
	return "decode json-rpc message: " + e.Message
}

// DecodeMessage decodes one message body. Its error is always a *DecodeError.
func DecodeMessage(body []byte) (*Message, error) {
	bad := &DecodeError{Code: errParseError, ID: nullID, Message: "parse error"}
	if !json.Valid(body) {
		return nil, bad
	}
	bad.Code = errInvalidRequest
	invalid := func(why string) (*Message, error) {
		bad.Message = "invalid request: " + why
		return nil, bad
	}

	var fields map[string]json.RawMessage
	if err := json.Unmarshal(body, &fields); err != nil || fields == nil {
		return invalid("not an object")
	}
	msg := &Message{Params: fields["params"], Result: fields["result"]}
	msg.ID, msg.HasID = fields["id"]
	idOK := !msg.HasID || validID(msg.ID)
	if msg.HasID && idOK {
		bad.ID = msg.ID
	}

	method, hasMethod := fields["method"]
	if !hasMethod {
		bad.Code = 0
		if !msg.HasID || !idOK || string(msg.ID) == "null" {
			return invalid("response without a usable id")
		}
		if raw, ok := fields["error"]; ok && json.Unmarshal(raw, &msg.Error) != nil {
			return invalid("response with a malformed error")
		}
		return msg, nil
	}

	switch {
	case !idOK:
		return invalid("id must be a string, number or null")
	case json.Unmarshal(fields["jsonrpc"], &msg.JSONRPC) != nil || msg.JSONRPC != jsonrpcVersion:
		return invalid(`jsonrpc must be "2.0"`)
	case json.Unmarshal(method, &msg.Method) != nil || msg.Method == "":
		return invalid("method must be a non-empty string")
	case !validParams(msg.Params):
		return invalid("params must be an object or array")
	}
	return msg, nil
}

func validID(id json.RawMessage) bool {
	return id[0] == '"' || id[0] == '-' || id[0] >= '0' && id[0] <= '9' || string(id) == "null"
}

// validParams also accepts null, which some clients send for absent params.
func validParams(params json.RawMessage) bool {
	return len(params) == 0 || params[0] == '{' || params[0] == '[' || string(params) == "null"
}

// idKey maps equal ids to equal strings and keeps 1 and "1" apart.
func idKey(id json.RawMessage) string {
	var text string
	if len(id) > 0 && id[0] == '"' && json.Unmarshal(id, &text) == nil {
		return "string:" + text
	}
	// 1 and 1.0 are the same number. Beyond 2^53 a float64 would merge distinct
	// ids, so those compare by their text.
	if n, err := strconv.ParseFloat(string(id), 64); err == nil && n == math.Trunc(n) && math.Abs(n) < 1<<53 {
		return "number:" + strconv.FormatInt(int64(n), 10)
	}
	return "raw:" + string(id)
}

func (m Message) IsRequest() bool {
	return m.Method != "" && m.HasID
}

func (m Message) IsNotification() bool {
	return m.Method != "" && !m.HasID
}

func (m Message) IsResponse() bool {
	return m.Method == "" && m.HasID
}

type ResponseError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

func (e *ResponseError) Error() string {
	if e == nil {
		return ""
	}
	return fmt.Sprintf("json-rpc error %d: %s", e.Code, e.Message)
}

type responseMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *ResponseError  `json:"error,omitempty"`
}

type notificationMessage struct {
	JSONRPC string `json:"jsonrpc"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type requestMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  any             `json:"params,omitempty"`
}

func (m responseMessage) MarshalJSON() ([]byte, error) {
	if m.Error != nil {
		return json.Marshal(struct {
			JSONRPC string          `json:"jsonrpc"`
			ID      json.RawMessage `json:"id"`
			Error   *ResponseError  `json:"error"`
		}{
			JSONRPC: m.JSONRPC,
			ID:      m.ID,
			Error:   m.Error,
		})
	}

	return json.Marshal(struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Result  any             `json:"result"`
	}{
		JSONRPC: m.JSONRPC,
		ID:      m.ID,
		Result:  m.Result,
	})
}

func newResultResponse(id json.RawMessage, result any) responseMessage {
	return responseMessage{JSONRPC: jsonrpcVersion, ID: id, Result: result}
}

func newErrorResponse(id json.RawMessage, code int, message string) responseMessage {
	return responseMessage{
		JSONRPC: jsonrpcVersion,
		ID:      id,
		Error:   &ResponseError{Code: code, Message: message},
	}
}

func newNotification(method string, params any) notificationMessage {
	return notificationMessage{JSONRPC: jsonrpcVersion, Method: method, Params: params}
}

func newRequest(id json.RawMessage, method string, params any) requestMessage {
	return requestMessage{JSONRPC: jsonrpcVersion, ID: id, Method: method, Params: params}
}

type CancelError struct {
	Message string
}

func (e *CancelError) Error() string {
	if e == nil || e.Message == "" {
		return "request canceled"
	}
	return e.Message
}
