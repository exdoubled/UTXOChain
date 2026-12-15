package ledger

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"math"
	"time"
)

// Header commits to its parent and the ordered transaction list. The field offsets
// in Hash define its consensus encoding.
//
// Header 通过父块哈希和 Merkle 根绑定父块与有序交易列表。
// Hash 中的字段偏移决定区块头的共识编码。
type Header struct {
	Parent, MerkleRoot Hash
	Height, Nonce      uint64
	Timestamp          int64
}

// Block reserves position zero for the reward in every block except genesis.
//
// 除创世块外，Block 的首笔交易必须是矿工奖励。
type Block struct {
	Header       Header
	Transactions []Transaction
}

const headerBytes = 32 + 32 + 8 + 8 + 8

const maxFutureDrift = 2 * time.Hour

var ErrFutureBlock = errors.New("block timestamp exceeds the two-hour future limit")

// CheckFutureTime applies the receiving node's clock window to a new header. A
// header exactly at the limit is valid.
//
// CheckFutureTime 依据接收节点的本机时间检查新区块头。恰好位于时间上限的区块仍然有效。
func (h Header) CheckFutureTime(now time.Time) error {
	if h.Timestamp > now.Add(maxFutureDrift).Unix() {
		return ErrFutureBlock
	}
	return nil
}

// Hash uses fixed offsets and big-endian integers so every node hashes the same 88
// bytes regardless of the JSON representation.
//
// Hash 使用固定偏移和大端序整数，确保各节点对相同的 88 字节计算哈希，不受 JSON 格式影响。
func (h Header) Hash() Hash {
	var buf [headerBytes]byte
	copy(buf[:32], h.Parent[:])
	copy(buf[32:64], h.MerkleRoot[:])
	binary.BigEndian.PutUint64(buf[64:72], h.Height)
	binary.BigEndian.PutUint64(buf[72:80], uint64(h.Timestamp))
	binary.BigEndian.PutUint64(buf[80:], h.Nonce)
	return Digest(buf[:])
}

// MerkleRoot pairs transaction IDs in block order. An unpaired node is its own
// sibling at every level. An empty list yields the genesis root.
//
// MerkleRoot 按区块中的顺序配对交易编号。每一层落单的节点都与自身配对，
// 空列表返回创世块使用的根。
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

// Genesis is identical on every node, including after a database replay.
//
// Genesis 构造所有节点共用的创世块，数据库重放时也使用相同的初始状态。
func Genesis() Block { return Block{Header: Header{Timestamp: 1796083200}} }

// Size counts the header, transaction count and each length-prefixed transaction,
// including the reward.
//
// Size 计入区块头、交易数量、每笔交易的长度前缀和交易本体，奖励交易也占用空间。
func (b Block) Size() int {
	n := headerBytes + 8
	for _, tx := range b.Transactions {
		n += 8 + tx.Size()
	}
	return n
}

// HasProof checks the first twelve bits of the hash, equivalent to three leading
// hexadecimal zeros.
//
// HasProof 检查哈希的前十二位是否为零，相当于十六进制表示以三个零开头。
func HasProof(h Hash) bool { return h[0] == 0 && h[1]&0xf0 == 0 }

// Mine advances the nonce in place. Only a nil error confirms a valid proof, even if
// cancellation left a nonce in the candidate.
//
// Mine 直接修改候选块的 Nonce。只有返回 nil 才表示找到有效证明，
// 取消时保留的 Nonce 不能作为成功依据。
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

// Validate returns the UTXO set after this block and leaves the parent's set
// untouched. A transaction may spend earlier outputs in the block. The caller
// handles the local clock check.
//
// Validate 返回执行完整个区块后的 UTXO 集，保留父块状态。
// 普通交易可以花费本块中更早创建的普通交易输出。本机时钟检查由调用方负责。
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
	// Applying the reward last prevents the miner from spending it in the block that
	// creates it.
	// 最后才加入奖励输出，防止矿工在产生奖励的区块内就花掉它。
	reward.Apply(view)
	return view, nil
}

// LessHash orders hashes by their raw bytes for reproducible tie-breaking.
//
// LessHash 按原始字节比较哈希，使各节点在其他条件相同时能按固定顺序选择。
func LessHash(a, b Hash) bool { return bytes.Compare(a[:], b[:]) < 0 }
