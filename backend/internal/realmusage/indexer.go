package realmusage

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"sync"

	"github.com/gnolang/gno/gno.land/pkg/sdk/vm"
	abci "github.com/gnolang/gno/tm2/pkg/bft/abci/types"
	bfttypes "github.com/gnolang/gno/tm2/pkg/bft/types"
	"github.com/gnolang/gno/tm2/pkg/sdk/bank"
	"github.com/gnolang/gno/tm2/pkg/std"
)

// IndexerQuery is the GraphQL query that reads the transactions of one
// height from a tx-indexer (gnolang/tx-indexer), with the fields
// DecodeIndexerBlock needs. Variables: height, and limit (ask for one more
// transaction than the block holds, so an answer with more is seen).
const IndexerQuery = `query realmUsageBlockTxs($height: Int!, $limit: Int!) {
  getTransactions(where: {block_height: {eq: $height}}, order: {heightAndIndex: ASC}, limit: $limit) {
    index
    hash
    success
    block_height
    gas_wanted
    gas_used
    response {
      log
      error
      events {
        __typename
        ... on StorageDepositEvent { bytes_delta fee_delta { amount denom } pkg_path }
        ... on StorageUnlockEvent { bytes_delta fee_refund { amount denom } pkg_path }
      }
    }
  }
}`

// IndexerMaxLimit is the largest limit the tx-indexer accepts.
const IndexerMaxLimit = 10000

type indexerAnswer struct {
	Data *struct {
		GetTransactions []indexerTx `json:"getTransactions"`
	} `json:"data"`
	Errors json.RawMessage `json:"errors"`
}

type indexerTx struct {
	Index       *jsonInt64 `json:"index"`
	Hash        string     `json:"hash"`
	Success     *bool      `json:"success"`
	BlockHeight *jsonInt64 `json:"block_height"`
	GasWanted   jsonInt64  `json:"gas_wanted"`
	GasUsed     jsonInt64  `json:"gas_used"`
	Response    *struct {
		Log    string         `json:"log"`
		Error  string         `json:"error"`
		Events []indexerEvent `json:"events"`
	} `json:"response"`
}

type indexerEvent struct {
	Typename   string       `json:"__typename"`
	BytesDelta *jsonInt64   `json:"bytes_delta"`
	FeeDelta   *indexerCoin `json:"fee_delta"`
	FeeRefund  *indexerCoin `json:"fee_refund"`
	PkgPath    string       `json:"pkg_path"`
}

type indexerCoin struct {
	Amount jsonInt64 `json:"amount"`
	Denom  string    `json:"denom"`
}

// DecodeIndexerBlock turns the transactions of the block at height and the
// tx-indexer's answer to IndexerQuery for that height into the same usage
// records DecodeBlock gives from /block_results.
//
// It returns an error when the answer cannot stand for the block: a GraphQL
// error, another height, a number of transactions other than len(txs) (the
// indexer may lag behind the chain), or a transaction whose index or hash
// does not match the block's.
func DecodeIndexerBlock(height int64, txs []bfttypes.Tx, answer []byte) (*Block, error) {
	var a indexerAnswer
	if err := json.Unmarshal(answer, &a); err != nil {
		return nil, fmt.Errorf("indexer: %w", err)
	}
	if isJSONSet(a.Errors) {
		return nil, fmt.Errorf("indexer: graphql error: %q", truncate(string(a.Errors), maxErrorMessageLen))
	}
	if a.Data == nil {
		return nil, errors.New("indexer: no data")
	}
	itxs := a.Data.GetTransactions
	if len(itxs) != len(txs) {
		return nil, fmt.Errorf("indexer: %d txs for %d txs at height %d", len(itxs), len(txs), height)
	}
	results := make([]deliverTx, len(itxs))
	for i, it := range itxs {
		if it.BlockHeight == nil || int64(*it.BlockHeight) != height {
			return nil, fmt.Errorf("indexer: tx %d: not at height %d", i, height)
		}
		if it.Index == nil || int64(*it.Index) != int64(i) {
			return nil, fmt.Errorf("indexer: tx %d at height %d: wrong index", i, height)
		}
		if it.Success == nil || it.Response == nil {
			return nil, fmt.Errorf("indexer: tx %d at height %d: no result", i, height)
		}
		if it.Hash != indexerHash(txs[i]) {
			return nil, fmt.Errorf("indexer: tx %d at height %d: hash %q does not match the block", i, height, truncate(it.Hash, 64))
		}
		res, err := indexerResult(it)
		if err != nil {
			return nil, fmt.Errorf("indexer: tx %d at height %d: %w", i, height, err)
		}
		results[i] = res
	}
	return decodeResults(height, txs, results), nil
}

// indexerHash is the hash of tx as the tx-indexer prints it (and as Tx.Hash
// holds it).
func indexerHash(tx bfttypes.Tx) string {
	return base64.StdEncoding.EncodeToString(tx.Hash())
}

// indexerResult rebuilds the block_results entry of one transaction from
// the indexer's fields, so decodeTx reads it the same way.
func indexerResult(it indexerTx) (deliverTx, error) {
	var res deliverTx
	res.GasWanted, res.GasUsed = it.GasWanted, it.GasUsed
	res.ResponseBase.Log = it.Response.Log
	if !*it.Success {
		raw, err := indexerError(it.Response.Error)
		if err != nil {
			return res, err
		}
		res.ResponseBase.Error = raw
	}
	for _, ev := range it.Response.Events {
		raw, err := indexerEventJSON(ev)
		if err != nil {
			return res, err
		}
		res.ResponseBase.Events = append(res.ResponseBase.Events, raw)
	}
	return res, nil
}

// indexerError rebuilds the amino JSON of a transaction error from its text.
// The indexer prints only Error() of the node's abci.Error. Each registered
// error type of the chain (std, vm, bank) prints a fixed text and carries no
// value; any other error reaches the node as abci.StringError, whose text is
// the value. So a known fixed text gives its type, and the rest StringError.
// Known limits: a StringError whose text equals a fixed text reads as that
// type, and an error type newer than this build's gno module reads as
// StringError. Both only change error_kind, on rows marked source=indexer.
func indexerError(text string) (json.RawMessage, error) {
	if typeURL, ok := errorTypeForText()[text]; ok {
		return json.Marshal(struct {
			Type string `json:"@type"`
		}{typeURL})
	}
	return json.Marshal(struct {
		Type  string `json:"@type"`
		Value string `json:"value"`
	}{"/abci.StringError", text})
}

// indexerEventJSON rebuilds the raw block_results JSON of one event. Event
// kinds with no storage change need only their type: the decoder ignores
// their fields.
func indexerEventJSON(ev indexerEvent) (json.RawMessage, error) {
	switch ev.Typename {
	case "StorageDepositEvent":
		return json.Marshal(struct {
			Type       string     `json:"@type"`
			BytesDelta *jsonInt64 `json:"bytes_delta,omitempty"`
			FeeDelta   string     `json:"fee_delta"`
			PkgPath    string     `json:"pkg_path"`
		}{eventStorageDeposit, ev.BytesDelta, ev.FeeDelta.String(), ev.PkgPath})
	case "StorageUnlockEvent":
		return json.Marshal(struct {
			Type       string     `json:"@type"`
			BytesDelta *jsonInt64 `json:"bytes_delta,omitempty"`
			FeeRefund  string     `json:"fee_refund"`
			PkgPath    string     `json:"pkg_path"`
		}{eventStorageUnlock, ev.BytesDelta, ev.FeeRefund.String(), ev.PkgPath})
	case "GnoEvent":
		return json.Marshal(map[string]string{"@type": eventGno})
	case "TransferEvent":
		return json.Marshal(map[string]string{"@type": eventBankTransfer})
	case "":
		return nil, errors.New("event without __typename")
	default:
		// UnknownEvent, or a kind added to the indexer later: unknown, as
		// an unregistered @type is in block_results.
		return json.Marshal(map[string]string{"@type": "indexer." + ev.Typename})
	}
}

// String prints a coin as amino JSON does ("700ugnot"); a missing or empty
// coin prints "".
func (c *indexerCoin) String() string {
	if c == nil || (c.Denom == "" && c.Amount == 0) {
		return ""
	}
	return strconv.FormatInt(int64(c.Amount), 10) + c.Denom
}

var (
	errorTypesOnce sync.Once
	errorTypes     map[string]string
)

// errorTypeForText maps the Error() text of each registered abci.Error type
// with a fixed text to its amino type URL. A text two types share maps to
// neither: it falls back to StringError, never to a wrong type.
func errorTypeForText() map[string]string {
	errorTypesOnce.Do(func() {
		errorTypes = map[string]string{}
		shared := map[string]bool{}
		for _, pkg := range []interface {
			ReflectTypes() []reflect.Type
			TypeURLForType(reflect.Type) string
		}{std.Package, vm.Package, bank.Package} {
			for _, rt := range pkg.ReflectTypes() {
				text, ok := fixedErrorText(rt)
				if !ok || shared[text] {
					continue
				}
				if _, dup := errorTypes[text]; dup {
					delete(errorTypes, text)
					shared[text] = true
					continue
				}
				errorTypes[text] = pkg.TypeURLForType(rt)
			}
		}
	})
	return errorTypes
}

// fixedErrorText returns the Error() text of the zero value of rt, when rt
// is an abci.Error other than StringError (whose zero value prints "").
func fixedErrorText(rt reflect.Type) (text string, ok bool) {
	defer func() {
		if recover() != nil {
			text, ok = "", false
		}
	}()
	v := reflect.New(rt)
	e, isErr := v.Elem().Interface().(abci.Error)
	if !isErr {
		e, isErr = v.Interface().(abci.Error)
	}
	if !isErr {
		return "", false
	}
	text = e.Error()
	return text, text != ""
}
