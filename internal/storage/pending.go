package storage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"utxochain/internal/ledger"
)

// Pending reads the saved admission order only if both the block history and pool
// revision still match the in-memory store.
//
// Pending 仅在区块历史和交易池版本都与内存记录一致时，才按保存的入池顺序读取交易。
func (s *Store) Pending() ([]ledger.Transaction, error) {
	var raw []byte
	err := s.db.QueryRow("SELECT body FROM pending WHERE id=1 AND revision=? AND (SELECT coalesce(max(seq),0) FROM blocks)=?", s.poolRevision, s.sequence).Scan(&raw)
	if err != nil {
		return nil, err
	}
	var items []ledger.Transaction
	err = json.Unmarshal(raw, &items)
	return items, err
}

// A side block advances the sequence without changing the pool. A payment advances
// the revision without adding a block. Check both in the UPDATE to detect either
// stale view.
//
// 侧链块会推进区块序号，却不改变交易池。新付款会更新交易池版本，却不增加区块。
// UPDATE 同时核对两者，才能识别这两类过期状态。
func (s *Store) writePending(tx *sql.Tx, items []ledger.Transaction, sequence int64) error {
	raw, err := json.Marshal(items)
	if err != nil {
		return err
	}
	result, err := tx.Exec("UPDATE pending SET body=?,revision=revision+1 WHERE id=1 AND revision=? AND (SELECT coalesce(max(seq),0) FROM blocks)=?", raw, s.poolRevision, sequence)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil {
		return err
	}
	if rows != 1 {
		return errors.New("stale node database; reopen it")
	}
	return nil
}

// SavePending replaces the entire pool in one transaction so an eviction and the
// incoming payment survive a restart together.
//
// SavePending 在同一个事务里替换整个交易池，确保驱逐旧交易和接收新付款的结果在重启后同
// 时生效。
func (s *Store) SavePending(items []ledger.Transaction) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err = s.writePending(tx, items, s.sequence); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	s.poolRevision++
	return nil
}
