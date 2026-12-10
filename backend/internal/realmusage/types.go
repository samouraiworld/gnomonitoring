package realmusage

// MsgKind names the kind of a transaction message.
type MsgKind string

const (
	KindCall          MsgKind = "call"
	KindRun           MsgKind = "run"
	KindAddPackage    MsgKind = "add_package"
	KindEnablePackage MsgKind = "enable_package"
	KindRejectPackage MsgKind = "reject_package"
	KindSend          MsgKind = "send"
	KindUnknown       MsgKind = "unknown"
)

// RunRealm is the pseudo-realm that receives the gas and fee of MsgRun.
const RunRealm = "run"

const (
	gasFeeDenom        = "ugnot"
	maxErrorMessageLen = 200
)

// Amino type URLs of the messages this package decodes (gno v1.8.1).
const (
	typeURLCall          = "/vm.m_call"
	typeURLRun           = "/vm.m_run"
	typeURLAddPackage    = "/vm.m_addpkg"
	typeURLEnablePackage = "/vm.m_enable_pkg"
	typeURLRejectPackage = "/vm.m_reject_pkg"
	typeURLSend          = "/bank.MsgSend"
)

// Event type names read from block_results.
const (
	eventStorageDeposit = "/tm.StorageDepositEvent"
	eventStorageUnlock  = "/tm.StorageUnlockEvent"
	eventGno            = "/tm.Event"
	eventBankTransfer   = "/bank.TransferEvent"
)

// Block holds the usage records of one block.
type Block struct {
	Height int64
	Txs    []Tx
	// Realms holds one row per realm touched in the block, sorted by Realm.
	Realms []RealmUsage
	// UnknownMsgs counts messages of a type this package does not attribute,
	// including known types whose body failed to decode.
	UnknownMsgs int
	// UndecodableTxs counts transactions whose bytes could not be read at all.
	UndecodableTxs  int
	UnknownEvents   int
	MalformedEvents int
}

// Tx holds the usage record of one transaction.
type Tx struct {
	Index int
	// Hash is the base64 SHA-256 of the transaction bytes, as the
	// tx-indexer prints it.
	Hash    string
	Success bool
	// ErrorKind is the amino type of the error without its leading slash,
	// for example "std.OutOfGasError". Empty on success.
	ErrorKind string
	// ErrorMessage is the first line of the error text (or of the log when
	// the error carries no text), at most 200 bytes.
	ErrorMessage string
	GasWanted    int64 // from block_results
	GasUsed      int64 // from block_results
	FeeAmount    int64 // fee.gas_fee amount
	FeeDenom     string
	// DecodeError is set when the transaction bytes could not be read; Msgs
	// is then empty.
	DecodeError     string
	Msgs            []Msg
	Storage         []StorageDelta
	UnknownEvents   int
	MalformedEvents int
}

// Msg holds the usage record of one message, with its share of the
// transaction's gas and fee.
type Msg struct {
	Index   int
	Kind    MsgKind
	TypeURL string
	// Realm is the attribution target: the called realm, RunRealm, or the
	// package path of a package message. Empty for sends and unknown types.
	Realm string
	Func  string // MsgCall only
	// Caller is the signer the message names: caller, creator, approver,
	// sender or from_address.
	Caller string
	// Shares of the transaction totals; Estimated when the transaction has
	// more than one message (decision D6).
	GasWanted int64
	GasUsed   int64
	Fee       int64
	Estimated bool
	// Package source size, MsgAddPackage only.
	PkgFiles int
	PkgBytes int64
	// DecodeError is set when a known message type failed to decode; Kind is
	// then KindUnknown.
	DecodeError string
}

// StorageDelta is the storage change of one realm in one transaction, summed
// over its Storage events.
type StorageDelta struct {
	PkgPath    string
	BytesDelta int64
	// DepositDelta is fee_delta minus fee_refund, in ugnot.
	DepositDelta int64
	// Indirect is true when the transaction holds a MsgRun or when PkgPath is
	// not the realm of any of its messages.
	Indirect bool
}

// RealmUsage sums the usage of one realm over a block.
type RealmUsage struct {
	Realm       string
	Calls       int
	FailedCalls int
	Runs        int
	FailedRuns  int
	// Funcs counts calls per function name.
	Funcs map[string]int
	// Callers counts calls and runs per caller address.
	Callers map[string]int
	// ErrorKinds counts failed messages per error kind.
	ErrorKinds map[string]int
	GasWanted  int64
	GasUsed    int64
	Fees       int64 // ugnot
	// EstimatedGasUsed is the part of GasUsed that comes from even splits of
	// multi-message transactions; EstimatedMsgs counts those messages.
	EstimatedGasUsed int64
	EstimatedMsgs    int
	StorageBytes     int64
	DepositDelta     int64 // ugnot
	// IndirectWrites counts storage deltas flagged Indirect.
	IndirectWrites   int
	PackagesAdded    int
	PackagesEnabled  int
	PackagesRejected int
	SourceFiles      int
	SourceBytes      int64
}
