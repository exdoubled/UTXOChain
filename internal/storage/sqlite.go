// Package storage persists block history, active UTXOs and pending transactions in
// SQLite.
//
// storage 包使用 SQLite 保存区块历史、主链未花费输出和待确认交易。
package storage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	_ "modernc.org/sqlite"
	"os"
	"path/filepath"
	"sync"
	"utxochain/internal/chain"
	"utxochain/internal/filelock"
	"utxochain/internal/ledger"
)

// Store tracks the last committed block sequence and pool revision. The node
// serializes writes to keep those counters in sync with SQLite.
//
// Store 记录最近提交的区块序号和交易池版本。节点串行执行写入，
// 使两个计数与 SQLite 保持一致。
type Store struct {
	db           *sql.DB
	close        func() error
	sequence     int64
	poolRevision int64
}

// Close releases the database and directory lock once. Repeated calls cannot release
// a later owner's lock.
//
// Close 只释放一次数据库连接与目录锁。重复调用不会误释放后续持有者的锁。
func (s *Store) Close() error { return s.close() }

// Open takes exclusive ownership of the directory and checks the stored chain
// against replay. An initialization failure releases ownership before returning.
//
// Open 独占数据目录，通过重放核对已保存的链。初始化失败时，返回前会释放目录锁。
func Open(dir string) (*Store, *chain.Chain, error) {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return nil, nil, err
	}
	lock, err := filelock.Acquire(filepath.Join(dir, "chain.db.lock"))
	if err != nil {
		return nil, nil, fmt.Errorf("cannot own node directory %q (use a separate --data directory per node): %w", dir, err)
	}
	db, err := sql.Open("sqlite", filepath.Join(dir, "chain.db"))
	if err != nil {
		lock.Close()
		return nil, nil, err
	}
	db.SetMaxOpenConns(1)
	s := &Store{db: db, close: sync.OnceValue(func() error {
		return errors.Join(db.Close(), lock.Close())
	})}
	c, err := s.initialize()
	if err != nil {
		s.Close()
		return nil, nil, err
	}
	return s, c, nil
}
func (s *Store) initialize() (*chain.Chain, error) {
	_, err := s.db.Exec(`CREATE TABLE IF NOT EXISTS blocks(seq INTEGER PRIMARY KEY, hash TEXT NOT NULL UNIQUE, body BLOB NOT NULL, undo BLOB NOT NULL);
 CREATE TABLE IF NOT EXISTS mainchain(height INTEGER PRIMARY KEY,hash TEXT NOT NULL);
 CREATE TABLE IF NOT EXISTS utxo(txid TEXT NOT NULL,idx INTEGER NOT NULL,address TEXT NOT NULL,amount INTEGER NOT NULL,PRIMARY KEY(txid,idx));
 CREATE TABLE IF NOT EXISTS pending(id INTEGER PRIMARY KEY,revision INTEGER NOT NULL,body BLOB NOT NULL);
 INSERT OR IGNORE INTO pending VALUES(1,0,'[]');`)
	if err != nil {
		return nil, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	c := chain.New()
	genesis := c.Tip().Header.Hash()
	_, err = tx.Exec("INSERT OR IGNORE INTO mainchain VALUES(0,?)", genesis.String())
	if err != nil {
		return nil, err
	}
	// Replay by arrival order. Equal-height forks keep the first tip seen, so
	// sorting by height alone could select a different chain after restart.
	// 按接收顺序重放。等高分叉保留先到的链头，只按高度排序可能导致重启后选出不同的主链。
	rows, err := tx.Query("SELECT seq,hash,body,undo FROM blocks ORDER BY seq")
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var raw, undo []byte
		var seq int64
		var hash string
		if err = rows.Scan(&seq, &hash, &raw, &undo); err != nil {
			rows.Close()
			return nil, err
		}
		var b ledger.Block
		if err = json.Unmarshal(raw, &b); err != nil {
			rows.Close()
			return nil, err
		}
		if hash != b.Header.Hash().String() || seq != s.sequence+1 {
			rows.Close()
			return nil, errors.New("corrupt block index")
		}
		change, err := c.Replay(b)
		if err != nil {
			rows.Close()
			return nil, fmt.Errorf("replay: %w", err)
		}
		var savedUndo []chain.Entry
		if err = json.Unmarshal(undo, &savedUndo); err != nil || !sameEntries(savedUndo, change.Delta.Spent) {
			rows.Close()
			return nil, errors.New("block undo record differs from validated state")
		}
		s.sequence = seq
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	rows, err = tx.Query("SELECT height,hash FROM mainchain ORDER BY height")
	if err != nil {
		return nil, err
	}
	path := c.Path(c.Tip().Header.Hash())
	count := 0
	for rows.Next() {
		var height int
		var id string
		if err = rows.Scan(&height, &id); err != nil {
			rows.Close()
			return nil, err
		}
		if height != count || count >= len(path) || path[count].String() != id {
			rows.Close()
			return nil, errors.New("active chain index mismatch")
		}
		count++
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if count != len(path) {
		return nil, errors.New("incomplete active chain index")
	}
	rows, err = tx.Query("SELECT txid,idx,address,amount FROM utxo")
	if err != nil {
		return nil, err
	}
	saved := ledger.Coins{}
	for rows.Next() {
		var id string
		var p ledger.Outpoint
		var o ledger.Output
		if err = rows.Scan(&id, &p.Index, &o.Address, &o.Amount); err != nil {
			rows.Close()
			return nil, err
		}
		if err = p.TxID.UnmarshalText([]byte(id)); err != nil {
			rows.Close()
			return nil, err
		}
		if p.TxID.String() != id {
			rows.Close()
			return nil, errors.New("noncanonical UTXO key")
		}
		saved[p] = o
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if !maps.Equal(saved, c.Coins()) {
		return nil, errors.New("stored UTXO differs from validated chain")
	}
	if err = tx.QueryRow("SELECT revision FROM pending WHERE id=1").Scan(&s.poolRevision); err != nil {
		return nil, err
	}
	return c, tx.Commit()
}

// Undo entries come from map iteration. Order can vary, but the same outpoint must
// never appear twice.
//
// 撤销记录来自映射遍历，顺序可能变化，但同一输出点不能重复出现。
func sameEntries(a, b []chain.Entry) bool {
	if len(a) != len(b) {
		return false
	}
	expected := make(ledger.Coins, len(b))
	for _, entry := range b {
		expected[entry.Point] = entry.Output
	}
	for _, entry := range a {
		value, ok := expected[entry.Point]
		if !ok || value != entry.Output {
			return false
		}
		delete(expected, entry.Point)
	}
	return len(expected) == 0
}

// Save omits pool reconciliation. Use SaveBlock when switching branches can return
// payments to the pool or change existing entries.
//
// Save 不传入重建后的交易池。切换分支可能让交易重新入池或影响现有条目时，
// 应使用 SaveBlock。
func (s *Store) Save(change chain.Change) error {
	return s.SaveBlock(change, nil)
}

// SaveBlock commits the block, active path, UTXO changes and reconciled pool
// together. A nil pool leaves the stored pool untouched. A pointer to an empty slice
// clears it.
//
// SaveBlock 将区块、主链路径、UTXO 变化与重建后的交易池一并提交。
// 传入 nil 保留原交易池，传入空切片的指针则清空交易池。
func (s *Store) SaveBlock(change chain.Change, pending *[]ledger.Transaction) error {
	body, err := json.Marshal(change.Block)
	if err != nil {
		return err
	}
	undo, err := json.Marshal(change.Delta.Spent)
	if err != nil {
		return err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// A stale writer can have the right block sequence but an outdated pool if a
	// payment arrived since its last read.
	// 上次读取后若又有付款入池，写入方持有的区块序号可能仍然正确，交易池版本却已经过期。
	var revision int64
	if err = tx.QueryRow("SELECT revision FROM pending WHERE id=1").Scan(&revision); err != nil {
		return err
	}
	if revision != s.poolRevision {
		return errors.New("stale node database; reopen it")
	}
	if len(change.Connected) > 0 && pending == nil {
		for _, block := range change.Disconnected {
			if len(block.Transactions) > 1 {
				return errors.New("disconnected payments require a reconciled pool")
			}
		}
		var empty bool
		if err = tx.QueryRow("SELECT json_array_length(body)=0 FROM pending WHERE id=1").Scan(&empty); err != nil {
			return err
		}
		if !empty {
			return errors.New("active chain change requires reconciled pending transactions")
		}
	}
	_, err = tx.Exec("INSERT INTO blocks(seq,hash,body,undo) VALUES(?,?,?,?)", s.sequence+1, change.Block.Header.Hash().String(), body, undo)
	if err != nil {
		return err
	}
	for _, b := range change.Disconnected {
		if _, err = tx.Exec("DELETE FROM mainchain WHERE height=?", b.Header.Height); err != nil {
			return err
		}
	}
	for _, b := range change.Connected {
		if _, err = tx.Exec("INSERT INTO mainchain VALUES(?,?)", b.Header.Height, b.Header.Hash().String()); err != nil {
			return err
		}
	}
	for _, e := range change.ActiveDelta.Spent {
		if _, err = tx.Exec("DELETE FROM utxo WHERE txid=? AND idx=?", e.Point.TxID.String(), e.Point.Index); err != nil {
			return err
		}
	}
	for _, e := range change.ActiveDelta.Created {
		if _, err = tx.Exec("INSERT INTO utxo VALUES(?,?,?,?)", e.Point.TxID.String(), e.Point.Index, e.Output.Address, e.Output.Amount); err != nil {
			return err
		}
	}
	if pending != nil {
		if err = s.writePending(tx, *pending, s.sequence+1); err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.sequence++
	if pending != nil {
		s.poolRevision++
	}
	return nil
}
