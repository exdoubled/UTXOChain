package storage

import (
	"database/sql"
	"encoding/json"
	"errors"
	"utxochain/internal/ledger"
)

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
