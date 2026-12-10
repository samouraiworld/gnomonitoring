package realmusage

import (
	"errors"
	"fmt"

	"github.com/gnolang/gno/gno.land/pkg/sdk/vm"
	"github.com/gnolang/gno/tm2/pkg/amino"
	"github.com/gnolang/gno/tm2/pkg/sdk/bank"
	"github.com/gnolang/gno/tm2/pkg/std"
	"google.golang.org/protobuf/encoding/protowire"
)

// anyMsg is one message of a transaction before decoding: its amino type URL
// and the binary of its concrete value.
type anyMsg struct {
	TypeURL string
	Value   []byte
}

// Field numbers of std.Tx and of an amino Any in the binary encoding.
const (
	txFieldMsgs  = 1
	txFieldFee   = 2
	anyFieldType = 1
	anyFieldVal  = 2
)

// splitTx reads the amino binary of a std.Tx without the type registry: the
// messages stay undecoded (type URL and value), the fee is decoded, and the
// other fields (signatures, memo, any later field) are skipped. A message
// type unknown to this build therefore cannot fail the whole transaction.
func splitTx(bz []byte) ([]anyMsg, std.Fee, error) {
	var (
		msgs []anyMsg
		fee  std.Fee
	)
	for len(bz) > 0 {
		num, typ, n := protowire.ConsumeTag(bz)
		if n < 0 {
			return nil, fee, fmt.Errorf("tx tag: %w", protowire.ParseError(n))
		}
		bz = bz[n:]
		if (num == txFieldMsgs || num == txFieldFee) && typ == protowire.BytesType {
			v, n := protowire.ConsumeBytes(bz)
			if n < 0 {
				return nil, fee, fmt.Errorf("tx field %d: %w", num, protowire.ParseError(n))
			}
			bz = bz[n:]
			if num == txFieldMsgs {
				m, err := splitAny(v)
				if err != nil {
					return nil, fee, err
				}
				msgs = append(msgs, m)
				continue
			}
			if err := amino.Unmarshal(v, &fee); err != nil {
				return nil, fee, fmt.Errorf("tx fee: %w", err)
			}
			continue
		}
		n = protowire.ConsumeFieldValue(num, typ, bz)
		if n < 0 {
			return nil, fee, fmt.Errorf("tx field %d: %w", num, protowire.ParseError(n))
		}
		bz = bz[n:]
	}
	return msgs, fee, nil
}

func splitAny(bz []byte) (anyMsg, error) {
	var m anyMsg
	for len(bz) > 0 {
		num, typ, n := protowire.ConsumeTag(bz)
		if n < 0 {
			return m, fmt.Errorf("msg tag: %w", protowire.ParseError(n))
		}
		bz = bz[n:]
		if (num == anyFieldType || num == anyFieldVal) && typ == protowire.BytesType {
			v, n := protowire.ConsumeBytes(bz)
			if n < 0 {
				return m, fmt.Errorf("msg field %d: %w", num, protowire.ParseError(n))
			}
			bz = bz[n:]
			if num == anyFieldType {
				m.TypeURL = string(v)
			} else {
				m.Value = v
			}
			continue
		}
		n = protowire.ConsumeFieldValue(num, typ, bz)
		if n < 0 {
			return m, fmt.Errorf("msg field %d: %w", num, protowire.ParseError(n))
		}
		bz = bz[n:]
	}
	if m.TypeURL == "" {
		return m, errors.New("msg without type URL")
	}
	return m, nil
}

// decodeMsg decodes one message of a known type. An unknown type, or a known
// type whose body does not decode, gives KindUnknown with the type URL kept.
func decodeMsg(index int, m anyMsg) Msg {
	out := Msg{Index: index, Kind: KindUnknown, TypeURL: m.TypeURL}
	var err error
	switch m.TypeURL {
	case typeURLCall:
		var c vm.MsgCall
		if err = amino.Unmarshal(m.Value, &c); err == nil {
			out.Kind, out.Realm, out.Func, out.Caller = KindCall, c.PkgPath, c.Func, c.Caller.String()
		}
	case typeURLRun:
		var r vm.MsgRun
		if err = amino.Unmarshal(m.Value, &r); err == nil {
			out.Kind, out.Realm, out.Caller = KindRun, RunRealm, r.Caller.String()
		}
	case typeURLAddPackage:
		var a vm.MsgAddPackage
		if err = amino.Unmarshal(m.Value, &a); err == nil {
			if a.Package == nil {
				err = errors.New("add package without package")
				break
			}
			out.Kind, out.Realm, out.Caller = KindAddPackage, a.Package.Path, a.Creator.String()
			for _, f := range a.Package.Files {
				if f == nil {
					continue
				}
				out.PkgFiles++
				out.PkgBytes += int64(len(f.Body))
			}
		}
	case typeURLEnablePackage:
		var e vm.MsgEnablePackage
		if err = amino.Unmarshal(m.Value, &e); err == nil {
			out.Kind, out.Realm, out.Caller = KindEnablePackage, e.PkgPath, e.Approver.String()
		}
	case typeURLRejectPackage:
		var r vm.MsgRejectPackage
		if err = amino.Unmarshal(m.Value, &r); err == nil {
			out.Kind, out.Realm, out.Caller = KindRejectPackage, r.PkgPath, r.Sender.String()
		}
	case typeURLSend:
		var s bank.MsgSend
		if err = amino.Unmarshal(m.Value, &s); err == nil {
			out.Kind, out.Caller = KindSend, s.FromAddress.String()
		}
	default:
		return out
	}
	if err != nil {
		out.Kind, out.Realm, out.Func, out.Caller = KindUnknown, "", "", ""
		out.PkgFiles, out.PkgBytes = 0, 0
		out.DecodeError = err.Error()
	}
	return out
}
