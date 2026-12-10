// Package realmusage turns a block's transactions and its raw block_results
// JSON into per-transaction and per-realm usage records.
//
// The package is pure: no RPC, no database, no clock. Callers pass the raw
// transaction bytes from /block and the raw JSON body of /block_results for
// the same height; DecodeBlock returns the records.
//
// Attribution rules (spec "realm usage", section 4, decision D6):
//
//   - A transaction with one message: all its gas and fee go to that
//     message's realm.
//   - A transaction with several messages: gas and fee are split evenly
//     between its messages (integer division; the remainder goes one unit at
//     a time to the first messages, so the shares add up to the totals) and
//     every share is flagged Estimated. The chain exposes gas per transaction
//     only.
//   - MsgCall goes to its pkg_path. MsgRun goes to the pseudo-realm "run";
//     the storage events it causes still go to their real pkg_path.
//     MsgAddPackage, MsgEnablePackage and MsgRejectPackage go to the package
//     path they name. bank.MsgSend and message types this package does not
//     know are kept in the transaction records but have no realm.
//   - Storage growth comes from /tm.StorageDepositEvent and
//     /tm.StorageUnlockEvent, attributed to the event's pkg_path. A storage
//     event is "indirect" when the transaction holds a MsgRun, or when its
//     pkg_path is not the realm of any message of the transaction.
//   - A failed transaction (Error != null) changed nothing: its gas and fee
//     still count, its calls count as failed, and the chain drops its events.
//   - Emitted events (/tm.Event) and /bank.TransferEvent are not attributed:
//     the pkg_path of an emitted event is often a library.
//
// Events are read from the raw JSON by their "@type", not through the typed
// amino client, so an event type added by a later chain version is counted as
// unknown instead of failing the whole block. Transactions are read the same
// way: the message envelope is split without the amino type registry, and
// only the known message types are decoded.
package realmusage
