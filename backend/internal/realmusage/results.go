package realmusage

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/gnolang/gno/tm2/pkg/std"
)

// jsonInt64 reads an int64 that amino JSON writes as a string ("123"); a
// bare number and null are accepted too.
type jsonInt64 int64

func (v *jsonInt64) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*v = 0
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		b = []byte(s)
	}
	n, err := strconv.ParseInt(string(b), 10, 64)
	if err != nil {
		return err
	}
	*v = jsonInt64(n)
	return nil
}

type rpcEnvelope struct {
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

type blockResults struct {
	Height  *jsonInt64 `json:"height"`
	Results *struct {
		DeliverTx []deliverTx `json:"deliver_tx"`
	} `json:"results"`
}

// deliverTx mirrors abci.ResponseDeliverTx as the RPC prints it: Go field
// names, no JSON tags. Events stay raw so each one is read by its "@type".
type deliverTx struct {
	ResponseBase struct {
		Error  json.RawMessage
		Events []json.RawMessage
		Log    string
	}
	GasWanted jsonInt64
	GasUsed   jsonInt64
}

// parseBlockResults reads the body of /block_results: either the whole
// JSON-RPC response or its "result" object.
func parseBlockResults(raw []byte) (*blockResults, error) {
	var env rpcEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("block_results: %w", err)
	}
	if isJSONSet(env.Error) {
		return nil, fmt.Errorf("block_results: rpc error: %s", truncate(string(env.Error), maxErrorMessageLen))
	}
	body := raw
	if isJSONSet(env.Result) {
		body = env.Result
	}
	var br blockResults
	if err := json.Unmarshal(body, &br); err != nil {
		return nil, fmt.Errorf("block_results: %w", err)
	}
	if br.Results == nil {
		return nil, errors.New("block_results: no results object")
	}
	return &br, nil
}

func isJSONSet(r json.RawMessage) bool {
	r = bytes.TrimSpace(r)
	return len(r) > 0 && string(r) != "null"
}

// parseError reads the amino JSON of a tx error, for example
// {"@type":"/std.OutOfGasError"} or {"@type":"/abci.StringError","value":"..."}.
// It returns the kind (type without the leading slash) and the first line of
// the error text, or of log when the error has no text.
func parseError(raw json.RawMessage, log string) (kind, msg string) {
	var e struct {
		Type  string          `json:"@type"`
		Value json.RawMessage `json:"value"`
	}
	kind = "unknown"
	if err := json.Unmarshal(raw, &e); err == nil && e.Type != "" {
		kind = strings.TrimPrefix(e.Type, "/")
	}
	var text string
	if isJSONSet(e.Value) {
		if err := json.Unmarshal(e.Value, &text); err != nil {
			text = ""
		}
	}
	if strings.TrimSpace(text) == "" {
		text = log
	}
	return kind, firstLine(text)
}

func firstLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[:i])
	}
	return truncate(s, maxErrorMessageLen)
}

// truncate cuts s to at most n bytes without splitting a UTF-8 rune.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	s = s[:n]
	for len(s) > 0 && !utf8.ValidString(s) {
		s = s[:len(s)-1]
	}
	return s
}

// storageEvent is one Storage event read from block_results.
type storageEvent struct {
	PkgPath      string
	BytesDelta   int64
	DepositDelta int64 // ugnot: +fee_delta for a deposit, -fee_refund for an unlock
}

// eventClass says how parseEvent classed an event.
type eventClass int

const (
	eventIgnored   eventClass = iota // known, not attributed (/tm.Event, /bank.TransferEvent)
	eventStorage                     // storage event, returned
	eventUnknown                     // unknown @type
	eventMalformed                   // not an object, no @type, or bad fields
)

// parseEvent reads one raw event by its "@type".
func parseEvent(raw json.RawMessage) (storageEvent, eventClass) {
	var head struct {
		Type string `json:"@type"`
	}
	if err := json.Unmarshal(raw, &head); err != nil || head.Type == "" {
		return storageEvent{}, eventMalformed
	}
	switch head.Type {
	case eventGno, eventBankTransfer:
		return storageEvent{}, eventIgnored
	case eventStorageDeposit:
		var ev struct {
			BytesDelta *jsonInt64 `json:"bytes_delta"`
			FeeDelta   string     `json:"fee_delta"`
			PkgPath    string     `json:"pkg_path"`
		}
		if err := json.Unmarshal(raw, &ev); err != nil || ev.PkgPath == "" || ev.BytesDelta == nil {
			return storageEvent{}, eventMalformed
		}
		fee, ok := parseUgnot(ev.FeeDelta)
		if !ok {
			return storageEvent{}, eventMalformed
		}
		return storageEvent{PkgPath: ev.PkgPath, BytesDelta: int64(*ev.BytesDelta), DepositDelta: fee}, eventStorage
	case eventStorageUnlock:
		var ev struct {
			BytesDelta *jsonInt64 `json:"bytes_delta"`
			FeeRefund  string     `json:"fee_refund"`
			PkgPath    string     `json:"pkg_path"`
		}
		if err := json.Unmarshal(raw, &ev); err != nil || ev.PkgPath == "" || ev.BytesDelta == nil {
			return storageEvent{}, eventMalformed
		}
		fee, ok := parseUgnot(ev.FeeRefund)
		if !ok {
			return storageEvent{}, eventMalformed
		}
		return storageEvent{PkgPath: ev.PkgPath, BytesDelta: int64(*ev.BytesDelta), DepositDelta: -fee}, eventStorage
	default:
		return storageEvent{}, eventUnknown
	}
}

// parseUgnot reads a coin such as "700ugnot". An empty string is zero. Any
// other denomination is refused.
func parseUgnot(s string) (int64, bool) {
	if strings.TrimSpace(s) == "" {
		return 0, true
	}
	c, err := std.ParseCoin(s)
	if err != nil || c.Denom != gasFeeDenom {
		return 0, false
	}
	return c.Amount, true
}
