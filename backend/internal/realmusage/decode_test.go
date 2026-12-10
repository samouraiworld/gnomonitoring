package realmusage

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/gnolang/gno/gno.land/pkg/sdk/vm"
	"github.com/gnolang/gno/tm2/pkg/amino"
	bfttypes "github.com/gnolang/gno/tm2/pkg/bft/types"
	"github.com/gnolang/gno/tm2/pkg/crypto"
	"github.com/gnolang/gno/tm2/pkg/sdk/bank"
	"github.com/gnolang/gno/tm2/pkg/std"
	"github.com/stretchr/testify/require"
	"google.golang.org/protobuf/encoding/protowire"
)

const (
	addrA = "g1uzqhpyuus8zwvuaszwfv38f3actnz9ar5tg5ms"
	addrB = "g1lt7jpwadsg5qsujq4r049fx6ceuhcscqgwtw9q"
)

// makeTx amino-encodes a std.Tx the way a wallet does.
func makeTx(t *testing.T, gasWanted, fee int64, msgs ...std.Msg) bfttypes.Tx {
	t.Helper()
	bz, err := amino.Marshal(std.Tx{
		Msgs:       msgs,
		Fee:        std.NewFee(gasWanted, std.NewCoin("ugnot", fee)),
		Signatures: []std.Signature{{Signature: []byte{1, 2, 3}}},
		Memo:       "memo",
	})
	require.NoError(t, err)
	return bz
}

// makeRawTx writes a tx binary by hand, so it can hold message types this
// build does not know, or broken message bodies.
func makeRawTx(t *testing.T, fee std.Fee, msgs ...anyMsg) bfttypes.Tx {
	t.Helper()
	var bz []byte
	for _, m := range msgs {
		var a []byte
		a = protowire.AppendTag(a, anyFieldType, protowire.BytesType)
		a = protowire.AppendString(a, m.TypeURL)
		a = protowire.AppendTag(a, anyFieldVal, protowire.BytesType)
		a = protowire.AppendBytes(a, m.Value)
		bz = protowire.AppendTag(bz, txFieldMsgs, protowire.BytesType)
		bz = protowire.AppendBytes(bz, a)
	}
	feeBz, err := amino.Marshal(fee)
	require.NoError(t, err)
	bz = protowire.AppendTag(bz, txFieldFee, protowire.BytesType)
	bz = protowire.AppendBytes(bz, feeBz)
	return bz
}

// deliver writes one deliver_tx entry as the RPC prints it.
func deliver(errJSON string, gasWanted, gasUsed int64, log string, events ...string) string {
	if errJSON == "" {
		errJSON = "null"
	}
	ev := "null"
	if len(events) > 0 {
		ev = "[" + strings.Join(events, ",") + "]"
	}
	logJSON, _ := json.Marshal(log)
	return fmt.Sprintf(`{"ResponseBase":{"Error":%s,"Data":null,"Events":%s,"Log":%s,"Info":""},"GasWanted":"%d","GasUsed":"%d"}`,
		errJSON, ev, logJSON, gasWanted, gasUsed)
}

// results writes a whole /block_results JSON-RPC response.
func results(height int64, deliverTxs ...string) []byte {
	return []byte(fmt.Sprintf(`{"jsonrpc":"2.0","id":"","result":{"height":"%d","results":{"deliver_tx":[%s],"end_block":{},"begin_block":{}}}}`,
		height, strings.Join(deliverTxs, ",")))
}

func deposit(pkg string, bytes, fee int64) string {
	return fmt.Sprintf(`{"@type":"/tm.StorageDepositEvent","bytes_delta":"%d","fee_delta":"%dugnot","pkg_path":"%s"}`, bytes, fee, pkg)
}

func unlock(pkg string, bytes, refund int64) string {
	return fmt.Sprintf(`{"@type":"/tm.StorageUnlockEvent","bytes_delta":"%d","fee_refund":"%dugnot","pkg_path":"%s","refund_withheld":false}`, bytes, refund, pkg)
}

func TestDecodeMessageTypes(t *testing.T) {
	a, b := crypto.MustAddressFromString(addrA), crypto.MustAddressFromString(addrB)
	pkg := &std.MemPackage{Name: "foo", Path: "gno.land/r/demo/foo", Files: []*std.MemFile{
		{Name: "foo.gno", Body: "package foo\n"},
		{Name: "gnomod.toml", Body: "module = \"gno.land/r/demo/foo\"\n"},
	}}
	cases := []struct {
		name string
		msg  std.Msg
		want Msg
	}{
		{"call", vm.MsgCall{Caller: a, PkgPath: "gno.land/r/demo/foo", Func: "Bar", Args: []string{"1"}},
			Msg{Kind: KindCall, TypeURL: typeURLCall, Realm: "gno.land/r/demo/foo", Func: "Bar", Caller: addrA}},
		{"run", vm.MsgRun{Caller: a, Package: &std.MemPackage{Name: "main", Files: []*std.MemFile{{Name: "x.gno", Body: "package main"}}}},
			Msg{Kind: KindRun, TypeURL: typeURLRun, Realm: RunRealm, Caller: addrA}},
		{"add package", vm.MsgAddPackage{Creator: a, Package: pkg},
			Msg{Kind: KindAddPackage, TypeURL: typeURLAddPackage, Realm: "gno.land/r/demo/foo", Caller: addrA,
				PkgFiles: 2, PkgBytes: int64(len("package foo\n") + len("module = \"gno.land/r/demo/foo\"\n"))}},
		{"enable package", vm.MsgEnablePackage{Approver: b, PkgPath: "gno.land/r/demo/foo", PkgHeight: 7},
			Msg{Kind: KindEnablePackage, TypeURL: typeURLEnablePackage, Realm: "gno.land/r/demo/foo", Caller: addrB}},
		{"reject package", vm.MsgRejectPackage{Sender: b, PkgPath: "gno.land/r/demo/foo"},
			Msg{Kind: KindRejectPackage, TypeURL: typeURLRejectPackage, Realm: "gno.land/r/demo/foo", Caller: addrB}},
		{"send", bank.MsgSend{FromAddress: a, ToAddress: b, Amount: std.NewCoins(std.NewCoin("ugnot", 5))},
			Msg{Kind: KindSend, TypeURL: typeURLSend, Caller: addrA}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeBlock(10, []bfttypes.Tx{makeTx(t, 1000, 7, tc.msg)}, results(10, deliver("", 1000, 900, "")))
			require.NoError(t, err)
			require.Len(t, got.Txs, 1)
			tx := got.Txs[0]
			require.Empty(t, tx.DecodeError)
			require.True(t, tx.Success)
			require.Equal(t, int64(7), tx.FeeAmount)
			require.Equal(t, "ugnot", tx.FeeDenom)
			want := tc.want
			want.GasWanted, want.GasUsed, want.Fee = 1000, 900, 7
			require.Equal(t, []Msg{want}, tx.Msgs)
			require.Zero(t, got.UnknownMsgs)
		})
	}
}

func TestDecodeRealmRows(t *testing.T) {
	a := crypto.MustAddressFromString(addrA)
	b := crypto.MustAddressFromString(addrB)
	txs := []bfttypes.Tx{
		makeTx(t, 100, 10, vm.MsgCall{Caller: a, PkgPath: "gno.land/r/demo/foo", Func: "Bar"}),
		makeTx(t, 100, 10, vm.MsgCall{Caller: b, PkgPath: "gno.land/r/demo/foo", Func: "Baz"}),
		makeTx(t, 100, 10, vm.MsgCall{Caller: a, PkgPath: "gno.land/r/demo/foo", Func: "Bar"}),
		makeTx(t, 300, 30, vm.MsgRun{Caller: a, Package: &std.MemPackage{Name: "main", Files: []*std.MemFile{{Name: "x.gno", Body: "package main"}}}}),
		makeTx(t, 50, 5, vm.MsgRejectPackage{Sender: b, PkgPath: "gno.land/r/demo/bad"}),
	}
	br := results(5,
		deliver("", 100, 80, "", deposit("gno.land/r/demo/foo", 10, 1000)),
		deliver(`{"@type":"/vm.VMError","value":"panic: boom\nstack"}`, 100, 60, ""),
		deliver("", 100, 70, "", unlock("gno.land/r/demo/foo", -4, 400), deposit("gno.land/r/demo/lib", 3, 300)),
		deliver(`{"@type":"/std.OutOfGasError"}`, 300, 301, "out of gas\nmore"),
		deliver("", 50, 40, ""),
	)
	got, err := DecodeBlock(5, txs, br)
	require.NoError(t, err)
	require.Equal(t, "vm.VMError", got.Txs[1].ErrorKind)
	require.Equal(t, "panic: boom", got.Txs[1].ErrorMessage)
	require.Equal(t, "out of gas", got.Txs[3].ErrorMessage)

	foo := realmRow("gno.land/r/demo/foo")
	foo.Calls, foo.FailedCalls = 3, 1
	foo.Funcs["Bar"], foo.Funcs["Baz"] = 2, 1
	foo.Callers[addrA], foo.Callers[addrB] = 2, 1
	foo.ErrorKinds["vm.VMError"] = 1
	foo.GasWanted, foo.GasUsed, foo.Fees = 300, 210, 30
	foo.StorageBytes, foo.DepositDelta = 6, 600
	lib := realmRow("gno.land/r/demo/lib")
	lib.StorageBytes, lib.DepositDelta, lib.IndirectWrites = 3, 300, 1
	bad := realmRow("gno.land/r/demo/bad")
	bad.PackagesRejected = 1
	bad.GasWanted, bad.GasUsed, bad.Fees = 50, 40, 5
	run := realmRow(RunRealm)
	run.Runs, run.FailedRuns, run.Callers[addrA] = 1, 1, 1
	run.ErrorKinds["std.OutOfGasError"] = 1
	run.GasWanted, run.GasUsed, run.Fees = 300, 301, 30
	require.Equal(t, []RealmUsage{bad, foo, lib, run}, got.Realms)
}

func TestDecodeMultiMessageSplit(t *testing.T) {
	a := crypto.MustAddressFromString(addrA)
	tx := makeTx(t, 1001, 11,
		vm.MsgCall{Caller: a, PkgPath: "gno.land/r/demo/x", Func: "F"},
		vm.MsgCall{Caller: a, PkgPath: "gno.land/r/demo/y", Func: "G"},
		bank.MsgSend{FromAddress: a, ToAddress: a, Amount: std.NewCoins(std.NewCoin("ugnot", 1))},
	)
	got, err := DecodeBlock(0, []bfttypes.Tx{tx}, results(9, deliver("", 1001, 1000, "")))
	require.NoError(t, err)
	msgs := got.Txs[0].Msgs
	require.Len(t, msgs, 3)
	// 1000 / 3 = 333 r 1; 1001 / 3 = 333 r 2; 11 / 3 = 3 r 2.
	require.Equal(t, []int64{334, 333, 333}, []int64{msgs[0].GasUsed, msgs[1].GasUsed, msgs[2].GasUsed})
	require.Equal(t, []int64{334, 334, 333}, []int64{msgs[0].GasWanted, msgs[1].GasWanted, msgs[2].GasWanted})
	require.Equal(t, []int64{4, 4, 3}, []int64{msgs[0].Fee, msgs[1].Fee, msgs[2].Fee})
	for _, m := range msgs {
		require.True(t, m.Estimated)
	}
	require.Len(t, got.Realms, 2)
	require.Equal(t, int64(334), got.Realms[0].EstimatedGasUsed)
	require.Equal(t, 1, got.Realms[0].EstimatedMsgs)
}

func TestShareAddsUp(t *testing.T) {
	for _, total := range []int64{0, 1, 2, 7, 1000, 293931961} {
		for n := int64(1); n <= 7; n++ {
			var sum int64
			for i := int64(0); i < n; i++ {
				s := share(total, n, i)
				require.LessOrEqual(t, s-total/n, int64(1))
				sum += s
			}
			require.Equal(t, total, sum, "total %d n %d", total, n)
		}
	}
	require.Zero(t, share(10, 0, 0))
}

func TestDecodeUnknownAndBrokenMessages(t *testing.T) {
	a := crypto.MustAddressFromString(addrA)
	callBz, err := amino.Marshal(vm.MsgCall{Caller: a, PkgPath: "gno.land/r/demo/x", Func: "F"})
	require.NoError(t, err)
	fee := std.NewFee(100, std.NewCoin("ugnot", 10))
	tx := makeRawTx(t, fee,
		anyMsg{TypeURL: "/foo.m_future", Value: []byte{0x0a, 0x01, 0x41}},
		anyMsg{TypeURL: typeURLCall, Value: []byte{0xff, 0xff, 0xff}},
		anyMsg{TypeURL: typeURLCall, Value: callBz},
	)
	got, err := DecodeBlock(3, []bfttypes.Tx{tx}, results(3, deliver("", 100, 90, "")))
	require.NoError(t, err)
	msgs := got.Txs[0].Msgs
	require.Len(t, msgs, 3)
	require.Equal(t, KindUnknown, msgs[0].Kind)
	require.Equal(t, "/foo.m_future", msgs[0].TypeURL)
	require.Empty(t, msgs[0].DecodeError)
	require.Equal(t, KindUnknown, msgs[1].Kind)
	require.Equal(t, typeURLCall, msgs[1].TypeURL)
	require.NotEmpty(t, msgs[1].DecodeError)
	require.Empty(t, msgs[1].Realm)
	require.Equal(t, KindCall, msgs[2].Kind)
	require.Equal(t, 2, got.UnknownMsgs)
	// Unknown messages keep their gas share but give no realm row.
	require.Equal(t, int64(30), msgs[0].GasUsed)
	require.Len(t, got.Realms, 1)
	require.Equal(t, int64(30), got.Realms[0].GasUsed)
}

func TestDecodeUndecodableTx(t *testing.T) {
	br := results(4,
		deliver("", 10, 9, "", deposit("gno.land/r/demo/x", 5, 500)),
		deliver("", 10, 9, ""),
	)
	empty := makeRawTx(t, std.NewFee(10, std.NewCoin("ugnot", 1)))
	got, err := DecodeBlock(4, []bfttypes.Tx{{0xff, 0xff, 0xff, 0xff}, empty}, br)
	require.NoError(t, err)
	require.Equal(t, 2, got.UndecodableTxs)
	require.NotEmpty(t, got.Txs[0].DecodeError)
	require.Equal(t, "tx without messages", got.Txs[1].DecodeError)
	require.Nil(t, got.Txs[0].Msgs)
	require.Equal(t, int64(9), got.Txs[0].GasUsed)
	// The storage write is kept and, with no known message, is indirect.
	require.Equal(t, []StorageDelta{{PkgPath: "gno.land/r/demo/x", BytesDelta: 5, DepositDelta: 500, Indirect: true}}, got.Txs[0].Storage)
	x := realmRow("gno.land/r/demo/x")
	x.StorageBytes, x.DepositDelta, x.IndirectWrites = 5, 500, 1
	require.Equal(t, []RealmUsage{x}, got.Realms)
}

func TestDecodeEvents(t *testing.T) {
	a := crypto.MustAddressFromString(addrA)
	tx := makeTx(t, 100, 10, vm.MsgCall{Caller: a, PkgPath: "gno.land/r/demo/x", Func: "F"})
	cases := []struct {
		name               string
		events             []string
		storage            []StorageDelta
		unknown, malformed int
	}{
		{"no events", nil, nil, 0, 0},
		{"no storage event", []string{
			`{"@type":"/tm.Event","type":"Transfer","attrs":[],"pkg_path":"gno.land/p/nt/grc20/v0"}`,
			`{"@type":"/bank.TransferEvent","from":"a","to":"b","coins":"1ugnot"}`,
		}, nil, 0, 0},
		{"unknown type", []string{`{"@type":"/tm.FutureEvent","x":1}`}, nil, 1, 0},
		{"not an object", []string{`"text"`, `42`, `[1]`}, nil, 0, 3},
		{"no type", []string{`{"bytes_delta":"1","pkg_path":"gno.land/r/demo/x"}`, `{"@type":""}`}, nil, 0, 2},
		{"bad fields", []string{
			`{"@type":"/tm.StorageDepositEvent","bytes_delta":"x","fee_delta":"1ugnot","pkg_path":"gno.land/r/demo/x"}`,
			`{"@type":"/tm.StorageDepositEvent","bytes_delta":"1","fee_delta":"1ugnot"}`,
			`{"@type":"/tm.StorageDepositEvent","fee_delta":"1ugnot","pkg_path":"gno.land/r/demo/x"}`,
			`{"@type":"/tm.StorageDepositEvent","bytes_delta":"1","fee_delta":"1atom","pkg_path":"gno.land/r/demo/x"}`,
			`{"@type":"/tm.StorageUnlockEvent","bytes_delta":"-1","fee_refund":"bad","pkg_path":"gno.land/r/demo/x"}`,
			`{"@type":"/tm.StorageUnlockEvent","bytes_delta":99999999999999999999,"fee_refund":"1ugnot","pkg_path":"gno.land/r/demo/x"}`,
		}, nil, 0, 6},
		{"deposit and unlock summed per realm", []string{
			deposit("gno.land/r/demo/x", 100, 10000),
			deposit("gno.land/r/demo/y", 7, 700),
			unlock("gno.land/r/demo/x", -30, 3000),
			`{"@type":"/tm.StorageDepositEvent","bytes_delta":2,"fee_delta":"","pkg_path":"gno.land/r/demo/y"}`,
		}, []StorageDelta{
			{PkgPath: "gno.land/r/demo/x", BytesDelta: 70, DepositDelta: 7000},
			{PkgPath: "gno.land/r/demo/y", BytesDelta: 9, DepositDelta: 700, Indirect: true},
		}, 0, 0},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeBlock(1, []bfttypes.Tx{tx}, results(1, deliver("", 100, 90, "", tc.events...)))
			require.NoError(t, err)
			require.Equal(t, tc.storage, got.Txs[0].Storage)
			require.Equal(t, tc.unknown, got.UnknownEvents)
			require.Equal(t, tc.malformed, got.MalformedEvents)
			require.Equal(t, tc.unknown, got.Txs[0].UnknownEvents)
			require.Equal(t, tc.malformed, got.Txs[0].MalformedEvents)
		})
	}
}

func TestDecodeErrors(t *testing.T) {
	a := crypto.MustAddressFromString(addrA)
	tx := makeTx(t, 100, 10, vm.MsgCall{Caller: a, PkgPath: "gno.land/r/demo/x", Func: "F"})
	cases := []struct {
		name, err, log, kind, msg string
	}{
		{"typed error, no text, no log", `{"@type":"/std.OutOfGasError"}`, "", "std.OutOfGasError", ""},
		{"typed error with text", `{"@type":"/abci.StringError","value":"  first\nsecond"}`, "log", "abci.StringError", "first"},
		{"text not a string", `{"@type":"/vm.VMError","value":{"a":1}}`, "from log\nmore", "vm.VMError", "from log"},
		{"bare string error", `"oops"`, "the log", "unknown", "the log"},
		{"long text cut on a rune", `{"@type":"/x.E","value":"` + strings.Repeat("é", 150) + `"}`, "", "x.E", strings.Repeat("é", 100)},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeBlock(1, []bfttypes.Tx{tx}, results(1, deliver(tc.err, 100, 90, tc.log)))
			require.NoError(t, err)
			require.False(t, got.Txs[0].Success)
			require.Equal(t, tc.kind, got.Txs[0].ErrorKind)
			require.Equal(t, tc.msg, got.Txs[0].ErrorMessage)
			require.Equal(t, 1, got.Realms[0].FailedCalls)
		})
	}
}

func TestDecodeBlockInputs(t *testing.T) {
	a := crypto.MustAddressFromString(addrA)
	tx := makeTx(t, 100, 10, vm.MsgCall{Caller: a, PkgPath: "gno.land/r/demo/x", Func: "F"})
	one := deliver("", 100, 90, "")

	t.Run("result object without envelope", func(t *testing.T) {
		body := fmt.Sprintf(`{"height":"8","results":{"deliver_tx":[%s]}}`, one)
		got, err := DecodeBlock(8, []bfttypes.Tx{tx}, []byte(body))
		require.NoError(t, err)
		require.Len(t, got.Realms, 1)
	})
	t.Run("height 0 skips the check", func(t *testing.T) {
		_, err := DecodeBlock(0, []bfttypes.Tx{tx}, results(8, one))
		require.NoError(t, err)
	})
	t.Run("empty block", func(t *testing.T) {
		got, err := DecodeBlock(8, nil, []byte(`{"result":{"height":"8","results":{"deliver_tx":null}}}`))
		require.NoError(t, err)
		require.Empty(t, got.Txs)
		require.Empty(t, got.Realms)
	})
	errCases := []struct {
		name string
		txs  []bfttypes.Tx
		body string
		want string
	}{
		{"not json", []bfttypes.Tx{tx}, `{`, "block_results"},
		{"rpc error", []bfttypes.Tx{tx}, `{"jsonrpc":"2.0","error":{"code":-32603,"message":"no results"}}`, "rpc error"},
		{"no results", []bfttypes.Tx{tx}, `{"result":{"height":"8"}}`, "no results object"},
		{"other height", []bfttypes.Tx{tx}, string(results(9, one)), "height 9, want 8"},
		{"bad height", []bfttypes.Tx{tx}, `{"result":{"height":"x","results":{"deliver_tx":[]}}}`, "block_results"},
		{"fewer results", []bfttypes.Tx{tx, tx}, string(results(8, one)), "1 tx results for 2 txs"},
		{"more results", nil, string(results(8, one)), "1 tx results for 0 txs"},
		{"bad gas", []bfttypes.Tx{tx}, `{"result":{"height":"8","results":{"deliver_tx":[{"GasUsed":"x"}]}}}`, "block_results"},
	}
	for _, tc := range errCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := DecodeBlock(8, tc.txs, []byte(tc.body))
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
			require.Nil(t, got)
		})
	}
}

func FuzzParseEvent(f *testing.F) {
	for _, s := range []string{
		deposit("gno.land/r/demo/x", 1, 100),
		unlock("gno.land/r/demo/x", -1, 100),
		`{"@type":"/tm.Event","type":"T","attrs":[],"pkg_path":"p"}`,
		`{"@type":"/tm.StorageDepositEvent","bytes_delta":"1e9","fee_delta":"1ugnot","pkg_path":"p"}`,
		`{}`, `null`, `"x"`, `[`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		ev, class := parseEvent(raw)
		if class == eventStorage && ev.PkgPath == "" {
			t.Fatalf("storage event without pkg_path from %q", raw)
		}
		if class != eventStorage && ev != (storageEvent{}) {
			t.Fatalf("non-storage class %d returned %+v", class, ev)
		}
	})
}

func FuzzDecodeTx(f *testing.F) {
	a := crypto.MustAddressFromString(addrA)
	bz, err := amino.Marshal(std.Tx{
		Msgs: []std.Msg{vm.MsgCall{Caller: a, PkgPath: "gno.land/r/demo/x", Func: "F"}},
		Fee:  std.NewFee(1, std.NewCoin("ugnot", 1)),
	})
	if err != nil {
		f.Fatal(err)
	}
	f.Add(bz)
	f.Add([]byte{})
	f.Add([]byte{0x0a, 0x00})
	br := results(1, deliver("", 1, 1, ""))
	f.Fuzz(func(t *testing.T, raw []byte) {
		got, err := DecodeBlock(1, []bfttypes.Tx{raw}, br)
		if err != nil {
			t.Fatalf("one tx with one result must decode: %v", err)
		}
		if len(got.Txs) != 1 {
			t.Fatalf("got %d txs", len(got.Txs))
		}
	})
}
