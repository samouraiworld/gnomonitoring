package realmusage

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	bfttypes "github.com/gnolang/gno/tm2/pkg/bft/types"
	"github.com/stretchr/testify/require"
)

// indexerFixtureHeights are the gnoland-1 heights saved with their answer
// from the public tx-indexer (indexer_<height>.json, IndexerQuery): every
// height of the decoder fixtures, plus 2180636 (seven transactions).
var indexerFixtureHeights = []int64{2158711, 2170606, 2171633, 2180636, 2182457, 2182738, 2182754, 2182874, 2186176}

func loadIndexerFixture(t *testing.T, height int64) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", "gnoland-1", fmt.Sprintf("indexer_%d.json", height)))
	require.NoError(t, err)
	return b
}

// TestDecodeIndexerBlockMatchesNode: for the same block, the tx-indexer's
// answer gives exactly the records block_results gives.
func TestDecodeIndexerBlockMatchesNode(t *testing.T) {
	for _, h := range indexerFixtureHeights {
		t.Run(fmt.Sprint(h), func(t *testing.T) {
			txs, results := loadFixture(t, "gnoland-1", h)
			want, err := DecodeBlock(h, txs, results)
			require.NoError(t, err)
			got, err := DecodeIndexerBlock(h, txs, loadIndexerFixture(t, h))
			require.NoError(t, err)
			require.Equal(t, want, got)
		})
	}
}

// TestDecodeIndexerBlockCoversErrorsAndStorage: the fixtures hold what the
// mapping has to rebuild, so the match above means something.
func TestDecodeIndexerBlockCoversErrorsAndStorage(t *testing.T) {
	kinds := map[string]bool{}
	storage, txCount := 0, 0
	for _, h := range indexerFixtureHeights {
		txs, _ := loadFixture(t, "gnoland-1", h)
		b, err := DecodeIndexerBlock(h, txs, loadIndexerFixture(t, h))
		require.NoError(t, err)
		for _, tx := range b.Txs {
			txCount++
			kinds[tx.ErrorKind] = true
			storage += len(tx.Storage)
		}
	}
	require.True(t, kinds["std.OutOfGasError"], "a typed error")
	require.True(t, kinds["abci.StringError"], "a string error")
	require.Positive(t, storage)
	require.Greater(t, txCount, len(indexerFixtureHeights))
}

// editIndexerFixture applies edit to the transactions of a saved answer.
func editIndexerFixture(t *testing.T, height int64, edit func(txs []map[string]any) []map[string]any) []byte {
	t.Helper()
	var a struct {
		Data struct {
			GetTransactions []map[string]any `json:"getTransactions"`
		} `json:"data"`
	}
	require.NoError(t, json.Unmarshal(loadIndexerFixture(t, height), &a))
	a.Data.GetTransactions = edit(a.Data.GetTransactions)
	b, err := json.Marshal(a)
	require.NoError(t, err)
	return b
}

func TestDecodeIndexerBlockRefusesMismatch(t *testing.T) {
	const h = 2180636
	txs, _ := loadFixture(t, "gnoland-1", h)
	require.Len(t, txs, 7)

	cases := map[string][]byte{
		"fewer txs (indexer behind)": editIndexerFixture(t, h, func(x []map[string]any) []map[string]any { return x[:6] }),
		"no txs yet":                 []byte(`{"data":{"getTransactions":null}}`),
		"more txs": editIndexerFixture(t, h, func(x []map[string]any) []map[string]any {
			return append(x, x[0])
		}),
		"swapped order": editIndexerFixture(t, h, func(x []map[string]any) []map[string]any {
			x[0], x[1] = x[1], x[0]
			return x
		}),
		"other hash": editIndexerFixture(t, h, func(x []map[string]any) []map[string]any {
			x[2]["hash"] = "AAAA"
			return x
		}),
		"other height": editIndexerFixture(t, h, func(x []map[string]any) []map[string]any {
			x[3]["block_height"] = h + 1
			return x
		}),
		"no response": editIndexerFixture(t, h, func(x []map[string]any) []map[string]any {
			delete(x[4], "response")
			return x
		}),
		"graphql error": []byte(`{"errors":[{"message":"boom"}],"data":null}`),
		"no data":       []byte(`{}`),
		"not json":      []byte(`<html>502</html>`),
	}
	for name, answer := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := DecodeIndexerBlock(h, txs, answer)
			require.Error(t, err)
		})
	}
}

func TestIndexerErrorKinds(t *testing.T) {
	cases := []struct{ text, kind string }{
		{"out of gas error", "std.OutOfGasError"},
		{"insufficient funds error", "std.InsufficientFundsError"},
		{"invalid package path", "vm.InvalidPkgPathError"},
		{"some realm panic", "abci.StringError"},
		{"", "abci.StringError"},
	}
	for _, c := range cases {
		raw, err := indexerError(c.text)
		require.NoError(t, err)
		kind, _ := parseError(raw, "log line")
		require.Equal(t, c.kind, kind, c.text)
	}
}

func TestIndexerEventUnknownKind(t *testing.T) {
	answer := []byte(`{"data":{"getTransactions":[{"index":0,"hash":"%s","success":true,"block_height":5,"gas_wanted":10,"gas_used":5,
		"response":{"log":"","error":"","events":[{"__typename":"UnknownEvent"},{"__typename":"GnoEvent"},
		{"__typename":"StorageDepositEvent","fee_delta":{"amount":1,"denom":"ugnot"},"pkg_path":"gno.land/r/x"}]}}]}}`)
	txs := []bfttypes.Tx{[]byte("not a tx")}
	hash := indexerHash(txs[0])
	b, err := DecodeIndexerBlock(5, txs, []byte(fmt.Sprintf(string(answer), hash)))
	require.NoError(t, err)
	require.Equal(t, 1, b.UnknownEvents)
	require.Equal(t, 1, b.MalformedEvents, "a storage event without bytes_delta is malformed, as in block_results")
	require.Equal(t, 1, b.UndecodableTxs)
}
