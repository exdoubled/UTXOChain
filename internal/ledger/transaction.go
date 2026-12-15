// Package ledger defines the consensus encoding and validation rules shared by all
// nodes.
//
// ledger 包定义所有节点共用的共识编码与验证规则。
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

// Hash stores 32 raw bytes. Text interfaces use 64 hexadecimal digits.
//
// Hash 保存 32 个原始字节，文本接口使用 64 位十六进制字符串。
type Hash [32]byte

// Digest applies SHA-256 twice to the encoded bytes, including for Merkle tree
// parents.
//
// Digest 对编码后的字节连续执行两次 SHA-256，计算 Merkle 树父节点时也遵循这一规则。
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

// Address uses this chain's version byte and the SHA-256 digest of the compressed
// public key.
//
// Address 使用本链的版本字节和压缩公钥的 SHA-256 摘要生成地址。
func Address(public []byte) string {
	h := sha256.Sum256(public)
	return base58.CheckEncode(h[:], addressVersion)
}

// ValidAddress checks the checksum, version and payload length. Ownership is
// verified separately when spending.
//
// ValidAddress 检查校验和、版本和载荷长度。输出归属在花费时另行验证。
func ValidAddress(s string) bool {
	if len(s) > 64 {
		return false
	}
	payload, v, err := base58.CheckDecode(s)
	return err == nil && v == addressVersion && len(payload) == 32
}

// Outpoint identifies one output. Two inputs may reference the same transaction as
// long as their output indexes differ.
//
// Outpoint 唯一定位一笔输出。两个输入可以引用同一笔交易，前提是输出序号不同。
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

// Transaction spends whole outputs. Any change must appear as a new output or the
// difference becomes a fee.
//
// Transaction 会完整花掉所引用的输出。找零必须作为新输出列出，否则差额会成为手续费。
type Transaction struct {
	// Height is zero for ordinary payments and binds each reward to its block
	// height.
	// 普通交易的 Height 为零，奖励交易的 Height 必须与所在区块的高度一致。
	Height  uint64
	Inputs  []Input
	Outputs []Output
}

// Coins maps each unspent output to its owner and amount at a particular point in
// validation.
//
// Coins 记录某一验证阶段每笔未花费输出的归属和金额。
type Coins map[Outpoint]Output

// Clone also copies key and signature bytes so a caller can modify a snapshot after
// the node releases its lock.
//
// Clone 同时复制公钥与签名字节，允许调用方在节点释放锁后独立修改快照。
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

// All inputs sign the same encoding, including every public key. Omitting signatures
// lets each signer work independently. The final ID and byte count include the
// signatures.
//
// 所有输入签署同一份包含全部公钥的编码。签名本身不参与签名摘要，各方可以独立签名。
// 计算最终交易编号和字节数时都要计入签名。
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

// Sign fills inputs owned by key. Set all public keys first because adding one later
// changes the digest for every input.
//
// Sign 只为该密钥对应的输入签名。必须先填好所有公钥，
// 事后增加公钥会改变全部输入的签名摘要。
func (tx *Transaction) Sign(key *btcec.PrivateKey) {
	digest := tx.signingHash()
	public := key.PubKey().SerializeCompressed()
	for i, in := range tx.Inputs {
		if bytes.Equal(in.PublicKey, public) {
			tx.Inputs[i].Signature = ecdsa.Sign(key, digest[:]).Serialize()
		}
	}
}

// OutputTotal rejects invalid addresses, nonpositive amounts and totals that would
// overflow int64.
//
// OutputTotal 拒绝无效地址、非正金额以及总额超出 int64 范围的输出。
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

// Fee verifies ownership, signatures and value conservation against the supplied
// UTXO view without consuming any inputs.
//
// Fee 在给定的 UTXO 视图上验证输出归属、签名和金额守恒，校验过程中不消耗输入。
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

// Apply consumes inputs and installs outputs in place. Call it only after validating
// the transaction against the same view.
//
// Apply 直接在给定视图中消耗输入并加入新输出。调用前必须在同一视图上完成交易验证。
func (tx Transaction) Apply(coins Coins) {
	for _, in := range tx.Inputs {
		delete(coins, in.Previous)
	}
	id := tx.ID()
	for i, out := range tx.Outputs {
		coins[Outpoint{id, uint32(i)}] = out
	}
}

// Reward creates the coinbase for height. The caller supplies the full payout,
// including fees.
//
// Reward 为指定高度构造奖励交易。调用方传入的总额必须包含手续费。
func Reward(height uint64, address string, amount int64) Transaction {
	return Transaction{Height: height, Outputs: []Output{{address, amount}}}
}
