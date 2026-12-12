package realmusage

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"sort"

	bfttypes "github.com/gnolang/gno/tm2/pkg/bft/types"
	"github.com/gnolang/gno/tm2/pkg/std"
)

// DecodeBlock turns the transactions of the block at height and the raw JSON
// of /block_results for that height into usage records.
//
// txs are the raw transactions of /block (Data.Txs). blockResults is either
// the whole JSON-RPC response of /block_results or its "result" object.
// height 0 skips the height check.
//
// It returns an error only when the inputs cannot be matched: block_results
// does not parse, names another height, or holds a different number of
// transactions. Problems inside one transaction or event are recorded in the
// result (DecodeError, unknown and malformed counters) and never stop the
// decoding of the rest.
func DecodeBlock(height int64, txs []bfttypes.Tx, blockResults []byte) (*Block, error) {
	br, err := parseBlockResults(blockResults)
	if err != nil {
		return nil, err
	}
	if height != 0 && br.Height != nil && int64(*br.Height) != height {
		return nil, fmt.Errorf("block_results: height %d, want %d", int64(*br.Height), height)
	}
	results := br.Results.DeliverTx
	if len(results) != len(txs) {
		return nil, fmt.Errorf("block_results: %d tx results for %d txs at height %d", len(results), len(txs), height)
	}
	return decodeResults(height, txs, results), nil
}

// decodeResults builds the records of a block from its transactions and one
// result per transaction, in the same order. Both sources (block_results and
// the tx-indexer) go through it, so they give the same records.
func decodeResults(height int64, txs []bfttypes.Tx, results []deliverTx) *Block {
	out := &Block{Height: height, Txs: make([]Tx, 0, len(txs))}
	for i := range txs {
		tx := decodeTx(i, txs[i], results[i])
		out.Txs = append(out.Txs, tx)
		if tx.DecodeError != "" {
			out.UndecodableTxs++
		}
		for _, m := range tx.Msgs {
			if m.Kind == KindUnknown {
				out.UnknownMsgs++
			}
		}
		out.UnknownEvents += tx.UnknownEvents
		out.MalformedEvents += tx.MalformedEvents
	}
	out.Realms = aggregate(out.Txs)
	return out
}

// decodeTx builds the record of one transaction. It never panics: a panic in
// a dependency while reading the bytes is turned into DecodeError.
func decodeTx(index int, raw bfttypes.Tx, res deliverTx) (tx Tx) {
	tx = Tx{
		Index:     index,
		Hash:      base64.StdEncoding.EncodeToString(raw.Hash()),
		Success:   !isJSONSet(res.ResponseBase.Error),
		GasWanted: int64(res.GasWanted),
		GasUsed:   int64(res.GasUsed),
	}
	if !tx.Success {
		tx.ErrorKind, tx.ErrorMessage = parseError(res.ResponseBase.Error, res.ResponseBase.Log)
	}
	tx.Storage, tx.UnknownEvents, tx.MalformedEvents = storageDeltas(res.ResponseBase.Events)

	msgs, fee, err := safeSplitTx(raw)
	if err != nil {
		// No message is known, so no storage write can be called direct.
		tx.DecodeError = err.Error()
		for i := range tx.Storage {
			tx.Storage[i].Indirect = true
		}
		return tx
	}
	tx.FeeAmount, tx.FeeDenom = fee.GasFee.Amount, fee.GasFee.Denom
	tx.Msgs = msgs
	attribute(&tx)
	return tx
}

func safeSplitTx(raw []byte) (msgs []Msg, fee std.Fee, err error) {
	defer func() {
		if r := recover(); r != nil {
			msgs, fee, err = nil, std.Fee{}, fmt.Errorf("decode panic: %v", r)
		}
	}()
	anys, fee, err := splitTx(raw)
	if err != nil {
		return nil, fee, err
	}
	if len(anys) == 0 {
		return nil, fee, errors.New("tx without messages")
	}
	msgs = make([]Msg, len(anys))
	for i, a := range anys {
		msgs[i] = safeDecodeMsg(i, a)
	}
	return msgs, fee, nil
}

func safeDecodeMsg(i int, a anyMsg) (m Msg) {
	defer func() {
		if r := recover(); r != nil {
			m = Msg{Index: i, Kind: KindUnknown, TypeURL: a.TypeURL, DecodeError: fmt.Sprintf("decode panic: %v", r)}
		}
	}()
	return decodeMsg(i, a)
}

// storageDeltas sums the Storage events of one transaction per pkg_path, in
// order of first appearance, and counts the unknown and malformed events.
func storageDeltas(events []json.RawMessage) (deltas []StorageDelta, unknown, malformed int) {
	pos := map[string]int{}
	for _, raw := range events {
		ev, class := parseEvent(raw)
		switch class {
		case eventUnknown:
			unknown++
			continue
		case eventMalformed:
			malformed++
			continue
		case eventIgnored:
			continue
		}
		i, ok := pos[ev.PkgPath]
		if !ok {
			i = len(deltas)
			pos[ev.PkgPath] = i
			deltas = append(deltas, StorageDelta{PkgPath: ev.PkgPath})
		}
		deltas[i].BytesDelta += ev.BytesDelta
		deltas[i].DepositDelta += ev.DepositDelta
	}
	return deltas, unknown, malformed
}

// attribute splits the transaction's gas and fee between its messages
// (decision D6) and flags the indirect storage deltas.
func attribute(tx *Tx) {
	n := int64(len(tx.Msgs))
	direct := map[string]bool{}
	hasRun := false
	for i := range tx.Msgs {
		m := &tx.Msgs[i]
		m.GasWanted = share(tx.GasWanted, n, int64(i))
		m.GasUsed = share(tx.GasUsed, n, int64(i))
		m.Fee = share(tx.FeeAmount, n, int64(i))
		m.Estimated = n > 1
		if m.Kind == KindRun {
			hasRun = true
		}
		if m.Realm != "" && m.Realm != RunRealm {
			direct[m.Realm] = true
		}
	}
	for i := range tx.Storage {
		tx.Storage[i].Indirect = hasRun || !direct[tx.Storage[i].PkgPath]
	}
}

// share returns message i's part of total split evenly over n messages. The
// remainder goes one unit at a time to the first messages, so the shares add
// up to total.
func share(total, n, i int64) int64 {
	if n <= 0 {
		return 0
	}
	s := total / n
	if i < total%n {
		s++
	}
	return s
}

// aggregate sums the transactions of a block per realm, sorted by realm.
func aggregate(txs []Tx) []RealmUsage {
	rows := map[string]*RealmUsage{}
	row := func(realm string) *RealmUsage {
		r, ok := rows[realm]
		if !ok {
			r = &RealmUsage{Realm: realm, Funcs: map[string]int{}, Callers: map[string]int{}, ErrorKinds: map[string]int{}}
			rows[realm] = r
		}
		return r
	}
	for _, tx := range txs {
		for _, m := range tx.Msgs {
			if m.Realm == "" {
				continue
			}
			r := row(m.Realm)
			r.GasWanted += m.GasWanted
			r.GasUsed += m.GasUsed
			if tx.FeeDenom == gasFeeDenom {
				r.Fees += m.Fee
			}
			if m.Estimated {
				r.EstimatedGasUsed += m.GasUsed
				r.EstimatedMsgs++
			}
			if !tx.Success {
				r.ErrorKinds[tx.ErrorKind]++
			}
			switch m.Kind {
			case KindCall:
				r.Calls++
				r.Funcs[m.Func]++
				r.Callers[m.Caller]++
				if !tx.Success {
					r.FailedCalls++
				}
			case KindRun:
				r.Runs++
				r.Callers[m.Caller]++
				if !tx.Success {
					r.FailedRuns++
				}
			case KindAddPackage:
				r.PackagesAdded++
				r.SourceFiles += m.PkgFiles
				r.SourceBytes += m.PkgBytes
			case KindEnablePackage:
				r.PackagesEnabled++
			case KindRejectPackage:
				r.PackagesRejected++
			}
		}
		for _, d := range tx.Storage {
			r := row(d.PkgPath)
			r.StorageBytes += d.BytesDelta
			r.DepositDelta += d.DepositDelta
			if d.Indirect {
				r.IndirectWrites++
			}
		}
	}
	out := make([]RealmUsage, 0, len(rows))
	for _, r := range rows {
		out = append(out, *r)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Realm < out[j].Realm })
	return out
}
