// Package realmusagestore stores the records of a decoded block
// (realmusage.Block) in the realm usage tables.
//
// It is the only link between the decoder and the database package: the
// database package takes plain rows, so the gno packages the decoder needs
// are linked only into binaries that import this package.
package realmusagestore

import (
	"errors"
	"time"

	"github.com/samouraiworld/gnomonitoring/backend/internal/database"
	"github.com/samouraiworld/gnomonitoring/backend/internal/realmusage"
	"gorm.io/gorm"
)

const ugnot = "ugnot"

// Store stores the records of one decoded block for chainID and marks its
// height done. source is where the block's results came from
// (database.RealmUsageSourceNode or RealmUsageSourceIndexer). Idempotent:
// storing the same block again changes nothing.
func Store(db *gorm.DB, chainID string, blockTime time.Time, b *realmusage.Block, source string) error {
	if b == nil {
		return errors.New("realmusagestore.Store: nil block")
	}
	rec := Records(b)
	rec.Source = source
	return database.StoreRealmUsageBlock(db, chainID, b.Height, blockTime, rec)
}

// Records turns a decoded block into rows. ChainID, Height and BlockTime
// are left empty: database.StoreRealmUsageBlock sets them.
//
//   - One realm_msgs row per message, sends and unknown types included
//     (empty PkgPath). A failed transaction fails all its messages. The fee
//     share counts only when the fee is paid in ugnot.
//   - One realm_storage_events row per transaction and package, as the
//     decoder sums them.
//   - One package change per message of a successful add, enable or reject.
func Records(b *realmusage.Block) database.RealmUsageRecords {
	var rec database.RealmUsageRecords
	for _, tx := range b.Txs {
		for _, m := range tx.Msgs {
			fee := int64(0)
			if tx.FeeDenom == ugnot {
				fee = m.Fee
			}
			rec.Msgs = append(rec.Msgs, database.RealmMsg{
				TxIndex:      tx.Index,
				MsgIndex:     m.Index,
				MsgType:      string(m.Kind),
				PkgPath:      m.Realm,
				Func:         m.Func,
				Caller:       m.Caller,
				Success:      tx.Success,
				GasUsedShare: m.GasUsed,
				GasEstimated: m.Estimated,
				FeeUgnot:     fee,
				ErrorKind:    tx.ErrorKind,
			})
			if change, ok := packageChange(tx.Success, m); ok {
				rec.Packages = append(rec.Packages, change)
			}
		}
		for _, d := range tx.Storage {
			rec.Storage = append(rec.Storage, database.RealmStorageEvent{
				TxIndex:           tx.Index,
				PkgPath:           d.PkgPath,
				BytesDelta:        d.BytesDelta,
				DepositDeltaUgnot: d.DepositDelta,
				Indirect:          d.Indirect,
			})
		}
	}
	return rec
}

// packageChange returns the realm_packages change of a message, if any.
func packageChange(success bool, m realmusage.Msg) (database.RealmPackageChange, bool) {
	if !success || m.Realm == "" {
		return database.RealmPackageChange{}, false
	}
	switch m.Kind {
	case realmusage.KindAddPackage:
		return database.RealmPackageChange{
			PkgPath: m.Realm, Change: database.RealmPackageAdded,
			Creator: m.Caller, FileCount: m.PkgFiles, SourceBytes: m.PkgBytes,
		}, true
	case realmusage.KindEnablePackage:
		return database.RealmPackageChange{PkgPath: m.Realm, Change: database.RealmPackageEnabled}, true
	case realmusage.KindRejectPackage:
		return database.RealmPackageChange{PkgPath: m.Realm, Change: database.RealmPackageRejected}, true
	}
	return database.RealmPackageChange{}, false
}
