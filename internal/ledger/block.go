package ledger

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"time"
)

type Header struct {
	Parent, MerkleRoot Hash
	Height, Nonce      uint64
	Timestamp          int64
}
type Block struct {
	Header       Header
	Transactions []Transaction
}

const headerBytes = 32 + 32 + 8 + 8 + 8

const maxFutureDrift = 2 * time.Hour

var ErrFutureBlock = errors.New("block timestamp exceeds the two-hour future limit")

// CheckFutureTime applies the receiving node's clock window to a new header.
func (h Header) CheckFutureTime(now time.Time) error {
	if h.Timestamp > now.Add(maxFutureDrift).Unix() {
		return ErrFutureBlock
	}
	return nil
}

func (h Header) Hash() Hash {
	var buf [headerBytes]byte
	copy(buf[:32], h.Parent[:])
	copy(buf[32:64], h.MerkleRoot[:])
	binary.BigEndian.PutUint64(buf[64:72], h.Height)
	binary.BigEndian.PutUint64(buf[72:80], uint64(h.Timestamp))
	binary.BigEndian.PutUint64(buf[80:], h.Nonce)
	return Digest(buf[:])
}
func MerkleRoot(txs []Transaction) Hash {
	if len(txs) == 0 {
		return Hash{}
	}
	level := make([]Hash, len(txs))
	for i, tx := range txs {
		level[i] = tx.ID()
	}
	for len(level) > 1 {
		next := make([]Hash, 0, (len(level)+1)/2)
		for i := 0; i < len(level); i += 2 {
			right := i + 1
			if right == len(level) {
				right = i
			}
			var pair [64]byte
			copy(pair[:32], level[i][:])
			copy(pair[32:], level[right][:])
			next = append(next, Digest(pair[:]))
		}
		level = next
	}
	return level[0]
}
func Genesis() Block { return Block{Header: Header{Timestamp: 1796083200}} }
func (b Block) Size() int {
	n := headerBytes + 8
	for _, tx := range b.Transactions {
		n += 8 + tx.Size()
	}
	return n
}
func HasProof(h Hash) bool { return h[0] == 0 && h[1]&0xf0 == 0 }
func Mine(ctx context.Context, b *Block) error {
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		if HasProof(b.Header.Hash()) {
			return nil
		}
		if b.Header.Nonce == math.MaxUint64 {
			return errors.New("nonce exhausted")
		}
		b.Header.Nonce++
	}
}

// Validate checks the time-independent rules shared by live admission and disk replay.
func (b Block) Validate(parent Header, coins Coins) (Coins, error) {
	if parent.Height == math.MaxUint64 || b.Header.Parent != parent.Hash() || b.Header.Height != parent.Height+1 || b.Header.Timestamp < parent.Timestamp {
		return nil, errors.New("invalid block linkage")
	}
	if b.Size() > MaxBlockBytes || len(b.Transactions) == 0 || !HasProof(b.Header.Hash()) || b.Header.MerkleRoot != MerkleRoot(b.Transactions) {
		return nil, errors.New("invalid block commitment, size or proof")
	}
	reward := b.Transactions[0]
	if reward.Height != b.Header.Height || len(reward.Inputs) != 0 || len(reward.Outputs) != 1 {
		return nil, errors.New("invalid coinbase")
	}
	payout, err := reward.OutputTotal()
	if err != nil {
		return nil, err
	}
	view := make(Coins, len(coins))
	for k, v := range coins {
		view[k] = v
	}
	// Reward outputs become spendable only after this block.
	allowed := Subsidy
	seen := map[Hash]bool{reward.ID(): true}
	for _, tx := range b.Transactions[1:] {
		id := tx.ID()
		if seen[id] {
			return nil, errors.New("duplicate transaction")
		}
		seen[id] = true
		fee, err := tx.Fee(view)
		if err != nil {
			return nil, err
		}
		if allowed > math.MaxInt64-fee {
			return nil, errors.New("fee overflow")
		}
		allowed += fee
		tx.Apply(view)
	}
	if payout != allowed {
		return nil, errors.New("incorrect mining reward")
	}
	reward.Apply(view)
	return view, nil
}
func LessHash(a, b Hash) bool { return bytes.Compare(a[:], b[:]) < 0 }
