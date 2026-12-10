package realmusage

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	bfttypes "github.com/gnolang/gno/tm2/pkg/bft/types"
	"github.com/stretchr/testify/require"
)

// The fixtures under testdata/<chain>/ are the raw RPC answers of /block and
// /block_results, saved unchanged:
//   - gnoland-1 from https://rpc.gno.land;
//   - onyx-1 from https://rpc.onyx.testnets.gno.land (gno core public RPC).
//
// Every expected value below was written by hand from those files and
// cross-checked against the public tx-indexer of each chain (hash, success,
// gas, fee, message type, caller, function, package files and source bytes):
// none was copied from the decoder's output.

// loadFixture reads one saved block and its block_results.
func loadFixture(t *testing.T, chain string, height int64) ([]bfttypes.Tx, []byte) {
	t.Helper()
	dir := filepath.Join("testdata", chain)
	blockJSON, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("block_%d.json", height)))
	require.NoError(t, err)
	var b struct {
		Result struct {
			Block struct {
				Data struct {
					Txs []string `json:"txs"`
				} `json:"data"`
			} `json:"block"`
		} `json:"result"`
	}
	require.NoError(t, json.Unmarshal(blockJSON, &b))
	txs := make([]bfttypes.Tx, len(b.Result.Block.Data.Txs))
	for i, s := range b.Result.Block.Data.Txs {
		txs[i], err = base64.StdEncoding.DecodeString(s)
		require.NoError(t, err)
	}
	results, err := os.ReadFile(filepath.Join(dir, fmt.Sprintf("block_results_%d.json", height)))
	require.NoError(t, err)
	return txs, results
}

func callMsg(i int, realm, fn, caller string, gw, gu, fee int64, est bool) Msg {
	return Msg{Index: i, Kind: KindCall, TypeURL: typeURLCall, Realm: realm, Func: fn, Caller: caller,
		GasWanted: gw, GasUsed: gu, Fee: fee, Estimated: est}
}

func realmRow(realm string) RealmUsage {
	return RealmUsage{Realm: realm, Funcs: map[string]int{}, Callers: map[string]int{}, ErrorKinds: map[string]int{}}
}

const (
	// gnoland-1 accounts and realms
	gnoswapUser = "g1uzqhpyuus8zwvuaszwfv38f3actnz9ar5tg5ms"
	dcaBot      = "g1lt7jpwadsg5qsujq4r049fx6ceuhcscqgwtw9q"
	gnsRealm    = "gno.land/r/gnoswap/gns"
	wugnotRealm = "gno.land/r/gnoland/wugnot"
	dcaRealm    = "gno.land/r/gnoswap/order/dca"
	reimbRealm  = "gno.land/r/g1qp5pt8cdq2f6kfdamn3yuxwg6quqnfpyewzz39/reimbursements/v2"
	oogMessage  = "gas used (293931961) exceeds tx's gas wanted (293931929) during operation: CPUCycles; simulate with consensus maximum (3000000000) to get real transaction usage"
	// onyx-1 accounts and realms
	feedRealm     = "gno.land/r/g1cme0uz73ppf59x8ndfzys94z4aqg5fv20j7lc7/feed"
	feedPoster    = "g1zcj9qqdexane9vpyxs5f7ffv2hnty464wdamlm"
	lastcallV1    = "gno.land/r/g104l2lqxm5t8r57wswljhy9dzy3qw76em7l6e4j/lastcall/v1"
	lastcallV10   = "gno.land/r/g1p8v5lkq5mqp7r8h8stcv4fgrwrx3zupvww9m85/lastcall/v10"
	roundtabRealm = "gno.land/r/g1clg66ctg04upf7tpaww5nmt0ymmuq0evm095h8/roundtab/v3"
	bricksRealm   = "gno.land/r/nym-bobkit001/bricks/v0"
)

type fixtureCase struct {
	chain  string
	height int64
	txs    []Tx
	realms []RealmUsage
	// block counters
	unknownMsgs int
}

func fixtureCases() []fixtureCase {
	var cases []fixtureCase

	// gnoland-1 2182738: one tx, two MsgCalls (gns.Approve, router.ExactInSwapRoute).
	// Gas used 175808694 / 2 = 87904347 each; gas wanted 193289663 / 2 =
	// 96644831 r 1; fee 193290 / 2 = 96645. Storage: gns +2175 -4266 = -2091
	// bytes, 217500 - 426600 = -209100 ugnot; wugnot -7 / -700; protocol_fee
	// +70 / +7000. wugnot and protocol_fee are not called: indirect.
	{
		gns := realmRow(gnsRealm)
		gns.Calls, gns.Funcs["Approve"], gns.Callers[gnoswapUser] = 1, 1, 1
		gns.GasWanted, gns.GasUsed, gns.Fees = 96644832, 87904347, 96645
		gns.EstimatedGasUsed, gns.EstimatedMsgs = 87904347, 1
		gns.StorageBytes, gns.DepositDelta = -2091, -209100
		router := realmRow("gno.land/r/gnoswap/router")
		router.Calls, router.Funcs["ExactInSwapRoute"], router.Callers[gnoswapUser] = 1, 1, 1
		router.GasWanted, router.GasUsed, router.Fees = 96644831, 87904347, 96645
		router.EstimatedGasUsed, router.EstimatedMsgs = 87904347, 1
		wugnot := realmRow(wugnotRealm)
		wugnot.StorageBytes, wugnot.DepositDelta, wugnot.IndirectWrites = -7, -700, 1
		fee := realmRow("gno.land/r/gnoswap/protocol_fee")
		fee.StorageBytes, fee.DepositDelta, fee.IndirectWrites = 70, 7000, 1
		cases = append(cases, fixtureCase{
			chain: "gnoland-1", height: 2182738,
			txs: []Tx{{
				Index: 0, Hash: "b58e+rXuxX0faHxfejAPRAzNwxA6o1TPKQ1sr+Cy6h4=", Success: true,
				GasWanted: 193289663, GasUsed: 175808694, FeeAmount: 193290, FeeDenom: "ugnot",
				Msgs: []Msg{
					callMsg(0, gnsRealm, "Approve", gnoswapUser, 96644832, 87904347, 96645, true),
					callMsg(1, "gno.land/r/gnoswap/router", "ExactInSwapRoute", gnoswapUser, 96644831, 87904347, 96645, true),
				},
				Storage: []StorageDelta{
					{PkgPath: gnsRealm, BytesDelta: -2091, DepositDelta: -209100},
					{PkgPath: wugnotRealm, BytesDelta: -7, DepositDelta: -700, Indirect: true},
					{PkgPath: "gno.land/r/gnoswap/protocol_fee", BytesDelta: 70, DepositDelta: 7000, Indirect: true},
				},
			}},
			realms: []RealmUsage{wugnot, gns, fee, router},
		})
	}

	// gnoland-1 2182754: one MsgCall wugnot.Withdraw, storage +7 / +700 on the called realm.
	{
		w := realmRow(wugnotRealm)
		w.Calls, w.Funcs["Withdraw"], w.Callers[gnoswapUser] = 1, 1, 1
		w.GasWanted, w.GasUsed, w.Fees = 13032188, 11848134, 13033
		w.StorageBytes, w.DepositDelta = 7, 700
		cases = append(cases, fixtureCase{
			chain: "gnoland-1", height: 2182754,
			txs: []Tx{{
				Index: 0, Hash: "gyLgU1NvcABUY8UKHJwKoaiHeddHph8ZGjeONXtsVN8=", Success: true,
				GasWanted: 13032188, GasUsed: 11848134, FeeAmount: 13033, FeeDenom: "ugnot",
				Msgs:    []Msg{callMsg(0, wugnotRealm, "Withdraw", gnoswapUser, 13032188, 11848134, 13033, false)},
				Storage: []StorageDelta{{PkgPath: wugnotRealm, BytesDelta: 7, DepositDelta: 700}},
			}},
			realms: []RealmUsage{w},
		})
	}

	// gnoland-1 2182874: one bank.MsgSend: no realm row.
	cases = append(cases, fixtureCase{
		chain: "gnoland-1", height: 2182874,
		txs: []Tx{{
			Index: 0, Hash: "p7BobvT9nT5Q3Ne93haka9K96WfCWO87qpyimXYkMZM=", Success: true,
			GasWanted: 983235, GasUsed: 936048, FeeAmount: 1027, FeeDenom: "ugnot",
			Msgs: []Msg{{Index: 0, Kind: KindSend, TypeURL: typeURLSend, Caller: "g1juss2tuc97sr77rn6vprhh9lr7d9e07uu68x59",
				GasWanted: 983235, GasUsed: 936048, Fee: 1027}},
		}},
		realms: []RealmUsage{},
	})

	// gnoland-1 2158711: failed (out of gas), six MsgCalls: 3 x position.CollectFee,
	// 3 x staker.CollectReward. Gas used 293931961 / 6 = 48988660 r 1; gas
	// wanted 293931929 / 6 = 48988654 r 5; fee 293932 / 6 = 48988 r 4.
	{
		const c = "g148cuh9tnxpedp59wthgkf8sh5dwj24tm4tdsjd"
		pos, stk := "gno.land/r/gnoswap/position", "gno.land/r/gnoswap/staker"
		p := realmRow(pos)
		p.Calls, p.FailedCalls, p.Funcs["CollectFee"], p.Callers[c] = 3, 3, 3, 3
		p.ErrorKinds["std.OutOfGasError"] = 3
		p.GasWanted, p.GasUsed, p.Fees = 3*48988655, 48988661+2*48988660, 3*48989
		p.EstimatedGasUsed, p.EstimatedMsgs = 48988661+2*48988660, 3
		s := realmRow(stk)
		s.Calls, s.FailedCalls, s.Funcs["CollectReward"], s.Callers[c] = 3, 3, 3, 3
		s.ErrorKinds["std.OutOfGasError"] = 3
		s.GasWanted, s.GasUsed, s.Fees = 2*48988655+48988654, 3*48988660, 48989+2*48988
		s.EstimatedGasUsed, s.EstimatedMsgs = 3*48988660, 3
		cases = append(cases, fixtureCase{
			chain: "gnoland-1", height: 2158711,
			txs: []Tx{{
				Index: 0, Hash: "k+rv5Po0o2fDkm4ThnD+w9J3fECeS2m6c+/qiPKKMlk=", Success: false,
				ErrorKind: "std.OutOfGasError", ErrorMessage: oogMessage,
				GasWanted: 293931929, GasUsed: 293931961, FeeAmount: 293932, FeeDenom: "ugnot",
				Msgs: []Msg{
					callMsg(0, pos, "CollectFee", c, 48988655, 48988661, 48989, true),
					callMsg(1, pos, "CollectFee", c, 48988655, 48988660, 48989, true),
					callMsg(2, pos, "CollectFee", c, 48988655, 48988660, 48989, true),
					callMsg(3, stk, "CollectReward", c, 48988655, 48988660, 48989, true),
					callMsg(4, stk, "CollectReward", c, 48988655, 48988660, 48988, true),
					callMsg(5, stk, "CollectReward", c, 48988654, 48988660, 48988, true),
				},
			}},
			realms: []RealmUsage{p, s},
		})
	}

	// gnoland-1 2182457: failed, /abci.StringError with a 210-byte message
	// (cut to 200), two MsgCalls. Gas used 108523305 / 2 = 54261652 r 1; gas
	// wanted 119720185 / 2 = 59860092 r 1; fee 119721 / 2 = 59860 r 1.
	{
		const c = "g1ezr0cxsyt4qtsm2dd4ce50kdlps8w7wa7v8x5t"
		const msg = "storage deposit processing encountered one or more errors: lockStorageDeposit failed for realm gno.land/r/gnoswap/gov/staker: unable to transfer deposit gno.land/r/gnoswap/gov/staker, vesting locked c"
		g := realmRow(gnsRealm)
		g.Calls, g.FailedCalls, g.Funcs["Approve"], g.Callers[c] = 1, 1, 1, 1
		g.ErrorKinds["abci.StringError"] = 1
		g.GasWanted, g.GasUsed, g.Fees = 59860093, 54261653, 59861
		g.EstimatedGasUsed, g.EstimatedMsgs = 54261653, 1
		st := realmRow("gno.land/r/gnoswap/gov/staker")
		st.Calls, st.FailedCalls, st.Funcs["Delegate"], st.Callers[c] = 1, 1, 1, 1
		st.ErrorKinds["abci.StringError"] = 1
		st.GasWanted, st.GasUsed, st.Fees = 59860092, 54261652, 59860
		st.EstimatedGasUsed, st.EstimatedMsgs = 54261652, 1
		cases = append(cases, fixtureCase{
			chain: "gnoland-1", height: 2182457,
			txs: []Tx{{
				Index: 0, Hash: "XWrNvTVvwe54yPv9JJcBXyBAUC0naQ6DRDalch0IRAA=", Success: false,
				ErrorKind: "abci.StringError", ErrorMessage: msg,
				GasWanted: 119720185, GasUsed: 108523305, FeeAmount: 119721, FeeDenom: "ugnot",
				Msgs: []Msg{
					callMsg(0, gnsRealm, "Approve", c, 59860093, 54261653, 59861, true),
					callMsg(1, "gno.land/r/gnoswap/gov/staker", "Delegate", c, 59860092, 54261652, 59860, true),
				},
			}},
			realms: []RealmUsage{g, st},
		})
	}

	// gnoland-1 2186176: two MsgCalls to the same realm and function. Gas used
	// 32717440 / 2 = 16358720; gas wanted 42532711 / 2 = 21266355 r 1; fee
	// 42533 / 2 = 21266 r 1. Only /tm.Event events: no storage.
	{
		d := realmRow(dcaRealm)
		d.Calls, d.Funcs["SetPairPriceLimit"], d.Callers[dcaBot] = 2, 2, 2
		d.GasWanted, d.GasUsed, d.Fees = 42532711, 32717440, 42533
		d.EstimatedGasUsed, d.EstimatedMsgs = 32717440, 2
		cases = append(cases, fixtureCase{
			chain: "gnoland-1", height: 2186176,
			txs: []Tx{{
				Index: 0, Hash: "a/aTDaHoL7y+jy1bz3iVWWYPWRGCTSr5JtJI5osi+H0=", Success: true,
				GasWanted: 42532711, GasUsed: 32717440, FeeAmount: 42533, FeeDenom: "ugnot",
				Msgs: []Msg{
					callMsg(0, dcaRealm, "SetPairPriceLimit", dcaBot, 21266356, 16358720, 21267, true),
					callMsg(1, dcaRealm, "SetPairPriceLimit", dcaBot, 21266355, 16358720, 21266, true),
				},
			}},
			realms: []RealmUsage{d},
		})
	}

	// gnoland-1 2170606: MsgAddPackage of reimbursements/v2, 5 files, 182187
	// source bytes. Code submission is inert: no storage event yet.
	{
		const creator = "g1qp5pt8cdq2f6kfdamn3yuxwg6quqnfpyewzz39"
		r := realmRow(reimbRealm)
		r.PackagesAdded, r.SourceFiles, r.SourceBytes = 1, 5, 182187
		r.GasWanted, r.GasUsed, r.Fees = 250000000, 235086034, 250000
		cases = append(cases, fixtureCase{
			chain: "gnoland-1", height: 2170606,
			txs: []Tx{{
				Index: 0, Hash: "qhVk4z3+E1ah0Xdhtcrw2+uQELJ1z87qamkWsT2pIA8=", Success: true,
				GasWanted: 250000000, GasUsed: 235086034, FeeAmount: 250000, FeeDenom: "ugnot",
				Msgs: []Msg{{Index: 0, Kind: KindAddPackage, TypeURL: typeURLAddPackage, Realm: reimbRealm, Caller: creator,
					GasWanted: 250000000, GasUsed: 235086034, Fee: 250000, PkgFiles: 5, PkgBytes: 182187}},
			}},
			realms: []RealmUsage{r},
		})
	}

	// gnoland-1 2171633: MsgEnablePackage of the same package; its storage
	// deposit (+89102 bytes, 8910200 ugnot) lands now, on the enabled realm.
	{
		const approver = "g1yaaa6rcp4ew5yjzdj4yms596wx2dtrj3a86704"
		r := realmRow(reimbRealm)
		r.PackagesEnabled = 1
		r.GasWanted, r.GasUsed, r.Fees = 100000000, 24771221, 1000000
		r.StorageBytes, r.DepositDelta = 89102, 8910200
		cases = append(cases, fixtureCase{
			chain: "gnoland-1", height: 2171633,
			txs: []Tx{{
				Index: 0, Hash: "0uX+wIzvF35nOUXni23ODCj/G64KiSxADNpeU6+fMZI=", Success: true,
				GasWanted: 100000000, GasUsed: 24771221, FeeAmount: 1000000, FeeDenom: "ugnot",
				Msgs: []Msg{{Index: 0, Kind: KindEnablePackage, TypeURL: typeURLEnablePackage, Realm: reimbRealm, Caller: approver,
					GasWanted: 100000000, GasUsed: 24771221, Fee: 1000000}},
				Storage: []StorageDelta{{PkgPath: reimbRealm, BytesDelta: 89102, DepositDelta: 8910200}},
			}},
			realms: []RealmUsage{r},
		})
	}

	// onyx-1 1758353: MsgRun (GovDAO script). Gas and fee go to "run"; its four
	// storage deposits go to their realms, all indirect.
	{
		const caller = "g1aeddlftlfk27ret5rf750d7w5dume3kcsm8r8m"
		run := realmRow(RunRealm)
		run.Runs, run.Callers[caller] = 1, 1
		run.GasWanted, run.GasUsed, run.Fees = 500000000, 64800677, 1000000
		dao := realmRow("gno.land/r/gov/dao")
		dao.StorageBytes, dao.DepositDelta, dao.IndirectWrites = 3171, 317100, 1
		impl := realmRow("gno.land/r/gov/dao/impl/v0")
		impl.StorageBytes, impl.DepositDelta, impl.IndirectWrites = 2562, 256200, 1
		mem := realmRow("gno.land/r/gov/dao/memberstore/v0")
		mem.StorageBytes, mem.DepositDelta, mem.IndirectWrites = 46750, 4675000, 1
		val := realmRow("gno.land/r/sys/validators/v0")
		val.StorageBytes, val.DepositDelta, val.IndirectWrites = 1276, 127600, 1
		cases = append(cases, fixtureCase{
			chain: "onyx-1", height: 1758353,
			txs: []Tx{{
				Index: 0, Hash: "5+auWiqXcRA/zCoukHaTRSXIfL5raBj+MWKwXdpph2Q=", Success: true,
				GasWanted: 500000000, GasUsed: 64800677, FeeAmount: 1000000, FeeDenom: "ugnot",
				Msgs: []Msg{{Index: 0, Kind: KindRun, TypeURL: typeURLRun, Realm: RunRealm, Caller: caller,
					GasWanted: 500000000, GasUsed: 64800677, Fee: 1000000}},
				Storage: []StorageDelta{
					{PkgPath: "gno.land/r/gov/dao", BytesDelta: 3171, DepositDelta: 317100, Indirect: true},
					{PkgPath: "gno.land/r/gov/dao/impl/v0", BytesDelta: 2562, DepositDelta: 256200, Indirect: true},
					{PkgPath: "gno.land/r/gov/dao/memberstore/v0", BytesDelta: 46750, DepositDelta: 4675000, Indirect: true},
					{PkgPath: "gno.land/r/sys/validators/v0", BytesDelta: 1276, DepositDelta: 127600, Indirect: true},
				},
			}},
			realms: []RealmUsage{dao, impl, mem, val, run},
		})
	}

	// onyx-1 1762423: four txs. Tx 0 is an auth MsgCreateSession: unknown to
	// realm usage, kept with its type URL, no realm. Txs 1-2 call
	// lastcall/v10.SetPrices from two accounts; tx 3 calls feed.Post (+90 / +9000).
	{
		const c1, c2 = "g19euz6j3pp64eltwp7swd9gk6dmjpvqcz6xmja5", "g1xpezwgjmdrf907dvt98hsqznt3vlxz3t3es6qu"
		lc := realmRow(lastcallV10)
		lc.Calls, lc.Funcs["SetPrices"], lc.Callers[c1], lc.Callers[c2] = 2, 2, 1, 1
		lc.GasWanted, lc.GasUsed, lc.Fees = 32000000, 12668451+15523995, 38400
		feed := realmRow(feedRealm)
		feed.Calls, feed.Funcs["Post"], feed.Callers[feedPoster] = 1, 1, 1
		feed.GasWanted, feed.GasUsed, feed.Fees = 120000000, 29244587, 120000
		feed.StorageBytes, feed.DepositDelta = 90, 9000
		cases = append(cases, fixtureCase{
			chain: "onyx-1", height: 1762423,
			txs: []Tx{
				{
					Index: 0, Hash: "e8O6UYi9RHcuSaNp86St2Ss8wfYnO39LlfDAqxGqLtI=", Success: true,
					GasWanted: 10000000, GasUsed: 1359674, FeeAmount: 20000, FeeDenom: "ugnot",
					Msgs: []Msg{{Index: 0, Kind: KindUnknown, TypeURL: "/auth.m_create_session",
						GasWanted: 10000000, GasUsed: 1359674, Fee: 20000}},
				},
				{
					Index: 1, Hash: "pX2zo8HZqKC+cTl/uHfPBuzwUv6+i1pZIe+YG//ARzE=", Success: true,
					GasWanted: 16000000, GasUsed: 12668451, FeeAmount: 19200, FeeDenom: "ugnot",
					Msgs: []Msg{callMsg(0, lastcallV10, "SetPrices", c1, 16000000, 12668451, 19200, false)},
				},
				{
					Index: 2, Hash: "GCwPzfbzuxwj6BbtLuWdFEz5FUxw4MDYur2xDM7Yjwo=", Success: true,
					GasWanted: 16000000, GasUsed: 15523995, FeeAmount: 19200, FeeDenom: "ugnot",
					Msgs: []Msg{callMsg(0, lastcallV10, "SetPrices", c2, 16000000, 15523995, 19200, false)},
				},
				{
					Index: 3, Hash: "pVx7i0j/cKMg1Ep0W6A+tgFjKMQwdzE8RAjn4c0YUGg=", Success: true,
					GasWanted: 120000000, GasUsed: 29244587, FeeAmount: 120000, FeeDenom: "ugnot",
					Msgs:    []Msg{callMsg(0, feedRealm, "Post", feedPoster, 120000000, 29244587, 120000, false)},
					Storage: []StorageDelta{{PkgPath: feedRealm, BytesDelta: 90, DepositDelta: 9000}},
				},
			},
			realms:      []RealmUsage{feed, lc},
			unknownMsgs: 1,
		})
	}

	// onyx-1 1762628: three txs: lastcall/v1.Buy (+5151 / +515100); a
	// two-message dca tx (gas used 32721762 / 2 = 16360881; gas wanted
	// 42538329 / 2 = 21269164 r 1; fee 42539 / 2 = 21269 r 1);
	// roundtab/v3.Settle (+1572 / +157200).
	{
		const buyer, settler = "g1xlc07hqt7hxh2mcdkcv6023z22fgh4xka3rcks", "g1ypm5jf6zfdym0r3xh0s470vpf5a65kk9hcnnxn"
		lc := realmRow(lastcallV1)
		lc.Calls, lc.Funcs["Buy"], lc.Callers[buyer] = 1, 1, 1
		lc.GasWanted, lc.GasUsed, lc.Fees = 50000000, 16428873, 50000
		lc.StorageBytes, lc.DepositDelta = 5151, 515100
		d := realmRow(dcaRealm)
		d.Calls, d.Funcs["SetPairPriceLimit"], d.Callers[dcaBot] = 2, 2, 2
		d.GasWanted, d.GasUsed, d.Fees = 42538329, 32721762, 42539
		d.EstimatedGasUsed, d.EstimatedMsgs = 32721762, 2
		rt := realmRow(roundtabRealm)
		rt.Calls, rt.Funcs["Settle"], rt.Callers[settler] = 1, 1, 1
		rt.GasWanted, rt.GasUsed, rt.Fees = 20000000, 7200907, 1000000
		rt.StorageBytes, rt.DepositDelta = 1572, 157200
		cases = append(cases, fixtureCase{
			chain: "onyx-1", height: 1762628,
			txs: []Tx{
				{
					Index: 0, Hash: "uJzb2Mefl6fc5h5mVkiIba8rAcBM9b/EDSHpcc7beTk=", Success: true,
					GasWanted: 50000000, GasUsed: 16428873, FeeAmount: 50000, FeeDenom: "ugnot",
					Msgs:    []Msg{callMsg(0, lastcallV1, "Buy", buyer, 50000000, 16428873, 50000, false)},
					Storage: []StorageDelta{{PkgPath: lastcallV1, BytesDelta: 5151, DepositDelta: 515100}},
				},
				{
					Index: 1, Hash: "RixwBAwrb6S0omIFQ5Fo5cXObs3Wk/wKt1Y2LW+JK88=", Success: true,
					GasWanted: 42538329, GasUsed: 32721762, FeeAmount: 42539, FeeDenom: "ugnot",
					Msgs: []Msg{
						callMsg(0, dcaRealm, "SetPairPriceLimit", dcaBot, 21269165, 16360881, 21270, true),
						callMsg(1, dcaRealm, "SetPairPriceLimit", dcaBot, 21269164, 16360881, 21269, true),
					},
				},
				{
					Index: 2, Hash: "CsYUitykF16NJNY1loRhuj5U4/ZtMGOlRy1A8uGUyUY=", Success: true,
					GasWanted: 20000000, GasUsed: 7200907, FeeAmount: 1000000, FeeDenom: "ugnot",
					Msgs:    []Msg{callMsg(0, roundtabRealm, "Settle", settler, 20000000, 7200907, 1000000, false)},
					Storage: []StorageDelta{{PkgPath: roundtabRealm, BytesDelta: 1572, DepositDelta: 157200}},
				},
			},
			realms: []RealmUsage{lc, rt, d},
		})
	}

	// onyx-1 1762668: failed feed.Post (out of gas, no error text: message
	// from the log's first line).
	{
		f := realmRow(feedRealm)
		f.Calls, f.FailedCalls, f.Funcs["Post"], f.Callers[feedPoster] = 1, 1, 1, 1
		f.ErrorKinds["std.OutOfGasError"] = 1
		f.GasWanted, f.GasUsed, f.Fees = 25000000, 25044410, 25000
		cases = append(cases, fixtureCase{
			chain: "onyx-1", height: 1762668,
			txs: []Tx{{
				Index: 0, Hash: "2gjFmarKh/FhIoYyzyCAcTLcaw6U6AOU5l6A/RX4a1w=", Success: false,
				ErrorKind:    "std.OutOfGasError",
				ErrorMessage: "gas used (25044410) exceeds tx's gas wanted (25000000) during operation: ReadFlat; simulate with consensus maximum (3000000000) to get real transaction usage",
				GasWanted:    25000000, GasUsed: 25044410, FeeAmount: 25000, FeeDenom: "ugnot",
				Msgs: []Msg{callMsg(0, feedRealm, "Post", feedPoster, 25000000, 25044410, 25000, false)},
			}},
			realms: []RealmUsage{f},
		})
	}

	// onyx-1 1762683: MsgAddPackage of gallery/v0, 8 files, 100066 source bytes.
	{
		const path, creator = "gno.land/r/nym-bobkit001/gallery/v0", "g1x4z24q2v95kct7yf7ez8g5kkysl58tnkez2gc9"
		g := realmRow(path)
		g.PackagesAdded, g.SourceFiles, g.SourceBytes = 1, 8, 100066
		g.GasWanted, g.GasUsed, g.Fees = 147265891, 133878133, 147266
		cases = append(cases, fixtureCase{
			chain: "onyx-1", height: 1762683,
			txs: []Tx{{
				Index: 0, Hash: "5sZx+BlUtfrvFB+AtN2YzN51qvvdsezGQrXTX3Nomp8=", Success: true,
				GasWanted: 147265891, GasUsed: 133878133, FeeAmount: 147266, FeeDenom: "ugnot",
				Msgs: []Msg{{Index: 0, Kind: KindAddPackage, TypeURL: typeURLAddPackage, Realm: path, Caller: creator,
					GasWanted: 147265891, GasUsed: 133878133, Fee: 147266, PkgFiles: 8, PkgBytes: 100066}},
			}},
			realms: []RealmUsage{g},
		})
	}

	// onyx-1 1762686: MsgEnablePackage of bricks/v0: deposit on bricks/v0
	// (direct) and on grc20reg (indirect: the package registers a token).
	{
		const approver = "g1yaee4f2qt8yyzse54wq7r897ndupnvxcyl6adz"
		b := realmRow(bricksRealm)
		b.PackagesEnabled = 1
		b.GasWanted, b.GasUsed, b.Fees = 46528726, 38773968, 93058
		b.StorageBytes, b.DepositDelta = 60789, 6078900
		reg := realmRow("gno.land/r/nt/grc20reg/v0")
		reg.StorageBytes, reg.DepositDelta, reg.IndirectWrites = 2228, 222800, 1
		cases = append(cases, fixtureCase{
			chain: "onyx-1", height: 1762686,
			txs: []Tx{{
				Index: 0, Hash: "YStBTib05arF/aQJudEG3l5TvwlwaiKeJhdJAT1I7sY=", Success: true,
				GasWanted: 46528726, GasUsed: 38773968, FeeAmount: 93058, FeeDenom: "ugnot",
				Msgs: []Msg{{Index: 0, Kind: KindEnablePackage, TypeURL: typeURLEnablePackage, Realm: bricksRealm, Caller: approver,
					GasWanted: 46528726, GasUsed: 38773968, Fee: 93058}},
				Storage: []StorageDelta{
					{PkgPath: "gno.land/r/nt/grc20reg/v0", BytesDelta: 2228, DepositDelta: 222800, Indirect: true},
					{PkgPath: bricksRealm, BytesDelta: 60789, DepositDelta: 6078900},
				},
			}},
			realms: []RealmUsage{reg, b},
		})
	}

	// onyx-1 1762627: lastcall/v1.Tick (+25261 / +2526100) and a bank send.
	{
		const ticker = "g1xju95dm48k9yzuh993j4jnqz4n8ksnr2459qnr"
		lc := realmRow(lastcallV1)
		lc.Calls, lc.Funcs["Tick"], lc.Callers[ticker] = 1, 1, 1
		lc.GasWanted, lc.GasUsed, lc.Fees = 50000000, 26086282, 50000
		lc.StorageBytes, lc.DepositDelta = 25261, 2526100
		cases = append(cases, fixtureCase{
			chain: "onyx-1", height: 1762627,
			txs: []Tx{
				{
					Index: 0, Hash: "iIqj6y7HQDJG30Dy1fiAPVxpPCINjPwId5MSAAaM/OA=", Success: true,
					GasWanted: 50000000, GasUsed: 26086282, FeeAmount: 50000, FeeDenom: "ugnot",
					Msgs:    []Msg{callMsg(0, lastcallV1, "Tick", ticker, 50000000, 26086282, 50000, false)},
					Storage: []StorageDelta{{PkgPath: lastcallV1, BytesDelta: 25261, DepositDelta: 2526100}},
				},
				{
					Index: 1, Hash: "uv39rWe8B0cZrNaPsMIkWVGwOm6dCkgjVl6daxNHjus=", Success: true,
					GasWanted: 3000000, GasUsed: 934661, FeeAmount: 1000000, FeeDenom: "ugnot",
					Msgs: []Msg{{Index: 0, Kind: KindSend, TypeURL: typeURLSend, Caller: "g1clg66ctg04upf7tpaww5nmt0ymmuq0evm095h8",
						GasWanted: 3000000, GasUsed: 934661, Fee: 1000000}},
				},
			},
			realms: []RealmUsage{lc},
		})
	}

	return cases
}

func TestDecodeBlockFixtures(t *testing.T) {
	for _, tc := range fixtureCases() {
		t.Run(fmt.Sprintf("%s/%d", tc.chain, tc.height), func(t *testing.T) {
			txs, results := loadFixture(t, tc.chain, tc.height)
			got, err := DecodeBlock(tc.height, txs, results)
			require.NoError(t, err)
			require.Equal(t, tc.height, got.Height)
			require.Equal(t, tc.txs, normalizeTxs(got.Txs))
			require.Equal(t, tc.realms, got.Realms)
			require.Equal(t, tc.unknownMsgs, got.UnknownMsgs)
			require.Zero(t, got.UndecodableTxs)
			require.Zero(t, got.UnknownEvents)
			require.Zero(t, got.MalformedEvents)
		})
	}
}

// normalizeTxs turns empty slices into nil so that a hand-written expectation
// without Storage compares equal.
func normalizeTxs(txs []Tx) []Tx {
	for i := range txs {
		if len(txs[i].Storage) == 0 {
			txs[i].Storage = nil
		}
	}
	return txs
}
