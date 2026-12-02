// Package ledger defines the consensus encoding and rules shared by every node.
package ledger

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"slices"

	"github.com/btcsuite/btcd/btcec/v2"
	"github.com/btcsuite/btcd/btcec/v2/ecdsa"
	"github.com/btcsuite/btcd/btcutil/base58"
)

type Hash [32]byte

func Digest(data []byte) Hash               { first := sha256.Sum256(data); return sha256.Sum256(first[:]) }
func (h Hash) String() string               { return hex.EncodeToString(h[:]) }
func (h Hash) MarshalText() ([]byte, error) { return []byte(h.String()), nil }
func (h *Hash) UnmarshalText(text []byte) error {
	if len(text) != 64 {
		return errors.New("expected 64 hex digits")
	}
	_, err := hex.Decode(h[:], text)
	return err
}

const addressVersion byte = 0x42
const MaxBlockBytes = 64 * 1024
const Subsidy int64 = 50

func Address(public []byte) string {
	h := sha256.Sum256(public)
	return base58.CheckEncode(h[:], addressVersion)
}
func ValidAddress(s string) bool {
	if len(s) > 64 {
		return false
	}
	payload, v, err := base58.CheckDecode(s)
	return err == nil && v == addressVersion && len(payload) == 32
}

type Outpoint struct {
	TxID  Hash
	Index uint32
}
type Input struct {
	Previous             Outpoint
	PublicKey, Signature []byte
}
type Output struct {
	Address string
	Amount  int64
}
type Transaction struct {
	// Height is zero for ordinary transactions and positive for block rewards.
	Height  uint64
	Inputs  []Input
	Outputs []Output
}
type Coins map[Outpoint]Output

func (tx Transaction) Clone() Transaction {
	tx.Inputs = slices.Clone(tx.Inputs)
	tx.Outputs = slices.Clone(tx.Outputs)
	for i := range tx.Inputs {
		tx.Inputs[i].PublicKey = slices.Clone(tx.Inputs[i].PublicKey)
		tx.Inputs[i].Signature = slices.Clone(tx.Inputs[i].Signature)
	}
	return tx
}

func put64(b *bytes.Buffer, v uint64) {
	var tmp [8]byte
	binary.BigEndian.PutUint64(tmp[:], v)
	b.Write(tmp[:])
}
func putBytes(b *bytes.Buffer, data []byte) { put64(b, uint64(len(data))); b.Write(data) }

func (tx Transaction) encode(signatures bool) []byte {
	var b bytes.Buffer
	b.WriteString("UTXOChain/tx/1")
	put64(&b, tx.Height)
	put64(&b, uint64(len(tx.Inputs)))
	for _, in := range tx.Inputs {
		b.Write(in.Previous.TxID[:])
		put64(&b, uint64(in.Previous.Index))
		putBytes(&b, in.PublicKey)
		if signatures {
			putBytes(&b, in.Signature)
		}
	}
	put64(&b, uint64(len(tx.Outputs)))
	for _, out := range tx.Outputs {
		putBytes(&b, []byte(out.Address))
		put64(&b, uint64(out.Amount))
	}
	return b.Bytes()
}
func (tx Transaction) ID() Hash          { return Digest(tx.encode(true)) }
func (tx Transaction) Size() int         { return len(tx.encode(true)) }
func (tx Transaction) signingHash() Hash { return Digest(tx.encode(false)) }

// Sign fills inputs owned by key. The caller first sets all public keys.
func (tx *Transaction) Sign(key *btcec.PrivateKey) {
	digest := tx.signingHash()
	public := key.PubKey().SerializeCompressed()
	for i, in := range tx.Inputs {
		if bytes.Equal(in.PublicKey, public) {
			tx.Inputs[i].Signature = ecdsa.Sign(key, digest[:]).Serialize()
		}
	}
}
func (tx Transaction) OutputTotal() (int64, error) {
	if len(tx.Outputs) == 0 {
		return 0, errors.New("missing outputs")
	}
	var total int64
	for _, out := range tx.Outputs {
		if out.Amount <= 0 || !ValidAddress(out.Address) || total > math.MaxInt64-out.Amount {
			return 0, errors.New("invalid output or total")
		}
		total += out.Amount
	}
	return total, nil
}

// Fee validates an ordinary transaction against a confirmed or candidate UTXO view.
func (tx Transaction) Fee(coins Coins) (int64, error) {
	if tx.Height != 0 || len(tx.Inputs) == 0 || tx.Size() > MaxBlockBytes {
		return 0, errors.New("invalid ordinary transaction")
	}
	outputs, err := tx.OutputTotal()
	if err != nil {
		return 0, err
	}
	digest := tx.signingHash()
	seen := make(map[Outpoint]bool)
	var inputs int64
	for _, in := range tx.Inputs {
		out, ok := coins[in.Previous]
		if !ok || seen[in.Previous] {
			return 0, fmt.Errorf("missing or repeated input %s:%d", in.Previous.TxID, in.Previous.Index)
		}
		seen[in.Previous] = true
		if len(in.PublicKey) != 33 || Address(in.PublicKey) != out.Address {
			return 0, errors.New("input owner mismatch")
		}
		pub, err := btcec.ParsePubKey(in.PublicKey)
		if err != nil {
			return 0, err
		}
		sig, err := ecdsa.ParseDERSignature(in.Signature)
		if err != nil || !bytes.Equal(sig.Serialize(), in.Signature) || !sig.Verify(digest[:], pub) {
			return 0, errors.New("invalid signature")
		}
		if out.Amount <= 0 || inputs > math.MaxInt64-out.Amount {
			return 0, errors.New("input value overflow")
		}
		inputs += out.Amount
	}
	if inputs < outputs {
		return 0, errors.New("outputs exceed inputs")
	}
	return inputs - outputs, nil
}

// Apply updates a view after the caller has validated the transaction.
func (tx Transaction) Apply(coins Coins) {
	for _, in := range tx.Inputs {
		delete(coins, in.Previous)
	}
	id := tx.ID()
	for i, out := range tx.Outputs {
		coins[Outpoint{id, uint32(i)}] = out
	}
}
func Reward(height uint64, address string, amount int64) Transaction {
	return Transaction{Height: height, Outputs: []Output{{address, amount}}}
}
