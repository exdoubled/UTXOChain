// Package mining selects valid transaction packages and assembles PoW candidates.
package mining

import (
	"errors"
	"math"
	"math/bits"
	"slices"
	"sort"
	"time"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
)

const exactClusterLimit = 8

type item struct {
	entry   mempool.Entry
	cost    int
	parents []int
}
type choice struct {
	indices []int
	size    int
	fee     int64
}

func items(entries []mempool.Entry) ([]item, [][]int) {
	all := make([]item, len(entries))
	index := map[ledger.Hash]int{}
	neighbors := make([][]int, len(entries))
	for i, e := range entries {
		index[e.Tx.ID()] = i
	}
	for i, e := range entries {
		all[i] = item{entry: e, cost: 8 + e.Tx.Size()}
		seen := map[int]bool{}
		for _, in := range e.Tx.Inputs {
			if j, ok := index[in.Previous.TxID]; ok && !seen[j] {
				seen[j] = true
				all[i].parents = append(all[i].parents, j)
				neighbors[i] = append(neighbors[i], j)
				neighbors[j] = append(neighbors[j], i)
			}
		}
	}
	seen := make([]bool, len(all))
	var groups [][]int
	for i := range all {
		if seen[i] {
			continue
		}
		group := []int{i}
		seen[i] = true
		for j := 0; j < len(group); j++ {
			for _, k := range neighbors[group[j]] {
				if !seen[k] {
					seen[k] = true
					group = append(group, k)
				}
			}
		}
		sort.Ints(group)
		groups = append(groups, group)
	}
	return all, groups
}
func denser(a, b choice) bool {
	if b.size == 0 {
		return true
	}
	ah, al := bits.Mul64(uint64(a.fee), uint64(b.size))
	bh, bl := bits.Mul64(uint64(b.fee), uint64(a.size))
	if ah != bh {
		return ah > bh
	}
	if al != bl {
		return al > bl
	}
	return a.size < b.size
}

// The baseline repeatedly selects a transaction plus all still-unselected ancestors.
func greedy(all []item, group []int, budget int) []choice {
	used := make([]bool, len(all))
	out := []choice{{}}
	current := choice{}
	for {
		best := choice{}
		for _, i := range group {
			if used[i] {
				continue
			}
			pkg := choice{}
			seen := map[int]bool{}
			var visit func(int)
			visit = func(j int) {
				if used[j] || seen[j] {
					return
				}
				seen[j] = true
				for _, p := range all[j].parents {
					visit(p)
				}
				pkg.indices = append(pkg.indices, j)
				pkg.size += all[j].cost
				pkg.fee += all[j].entry.Fee
			}
			visit(i)
			if current.size+pkg.size <= budget && denser(pkg, best) {
				best = pkg
			}
		}
		if best.size == 0 {
			break
		}
		for _, j := range best.indices {
			used[j] = true
		}
		current.indices = append(slices.Clone(current.indices), best.indices...)
		current.size += best.size
		current.fee += best.fee
		out = append(out, current)
	}
	return out
}
func options(all []item, group []int, budget int) []choice {
	if len(group) > exactClusterLimit {
		return greedy(all, group, budget)
	}
	local := map[int]int{}
	for i, j := range group {
		local[j] = i
	}
	var out []choice
	for mask := 0; mask < 1<<len(group); mask++ {
		c := choice{}
		valid := true
		for i, j := range group {
			if mask&(1<<i) == 0 {
				continue
			}
			for _, p := range all[j].parents {
				if mask&(1<<local[p]) == 0 {
					valid = false
					break
				}
			}
			c.indices = append(c.indices, j)
			c.fee += all[j].entry.Fee
			c.size += all[j].cost
		}
		if valid && c.size <= budget {
			out = append(out, c)
		}
	}
	return out
}
func better(fee int64, count int, prevFee int64, prevCount int) bool {
	return fee > prevFee || (fee == prevFee && count > prevCount)
}

type state struct {
	fee         int64
	count, size int
	prev        *state
	picked      []int
}

// Keep only combinations for which a larger budget buys a better result.
func combine(states []*state, opts []choice, budget int) []*state {
	bySize := map[int]*state{}
	for _, prev := range states {
		for _, o := range opts {
			size := prev.size + o.size
			if size > budget {
				continue
			}
			fee := prev.fee + o.fee
			n := prev.count + len(o.indices)
			old := bySize[size]
			if old == nil || better(fee, n, old.fee, old.count) {
				bySize[size] = &state{fee, n, size, prev, o.indices}
			}
		}
	}
	sizes := make([]int, 0, len(bySize))
	for s := range bySize {
		sizes = append(sizes, s)
	}
	sort.Ints(sizes)
	var out []*state
	for _, s := range sizes {
		v := bySize[s]
		if len(out) == 0 || better(v.fee, v.count, out[len(out)-1].fee, out[len(out)-1].count) {
			out = append(out, v)
		}
	}
	return out
}

type Preview struct {
	Policy       string
	Transactions []ledger.Hash
	Fees         int64
	Bytes        int
}

// Preserve the cluster choice on equal fees, including its tie-breaking rules.
func preferred(ancestor, cluster Preview) Preview {
	if ancestor.Fees > cluster.Fees {
		return ancestor
	}
	return cluster
}

func Build(parent ledger.Header, entries []mempool.Entry, address, policy string, capacity int) (ledger.Block, Preview, error) {
	t, err := prepare(parent, entries, address, policy, capacity)
	if err != nil {
		return t.base, Preview{}, err
	}
	b, info := t.assemble(policy)
	if policy == "cluster" && t.needsBaseline() {
		alt, ancestor := t.assemble("ancestor")
		if preferred(ancestor, info).Policy == "ancestor" {
			return alt, ancestor, nil
		}
	}
	return b, info, nil
}

type template struct {
	base   ledger.Block
	all    []item
	groups [][]int
	budget int
}

// Exact groups cover every feasible choice. Only a greedy group competing
// with other groups can lose a useful prefix under the remaining byte budget.
func (t template) needsBaseline() bool {
	if len(t.groups) < 2 {
		return false
	}
	for _, group := range t.groups {
		if len(group) > exactClusterLimit {
			return true
		}
	}
	return false
}

func prepare(parent ledger.Header, entries []mempool.Entry, address, policy string, capacity int) (template, error) {
	var t template
	if parent.Height == math.MaxUint64 {
		return t, errors.New("block height exhausted")
	}
	remaining := int64(math.MaxInt64 - ledger.Subsidy)
	for _, entry := range entries {
		if entry.Fee < 0 || entry.Fee > remaining {
			return t, errors.New("pool fee total out of range")
		}
		remaining -= entry.Fee
	}
	if !ledger.ValidAddress(address) {
		return t, errors.New("invalid mining address")
	}
	if policy != "cluster" && policy != "ancestor" {
		return t, errors.New("unknown mining policy")
	}
	reward := ledger.Reward(parent.Height+1, address, ledger.Subsidy)
	now := time.Now()
	if err := parent.CheckFutureTime(now); err != nil {
		return t, err
	}
	t.base = ledger.Block{Header: ledger.Header{Parent: parent.Hash(), Height: parent.Height + 1, Timestamp: max(now.Unix(), parent.Timestamp)}, Transactions: []ledger.Transaction{reward}}
	if capacity < t.base.Size() || capacity > ledger.MaxBlockBytes {
		return t, errors.New("invalid block capacity")
	}
	t.budget = capacity - t.base.Size()
	t.all, t.groups = items(entries)
	return t, nil
}

func (t template) assemble(policy string) (ledger.Block, Preview) {
	var info Preview
	b := t.base
	b.Transactions = []ledger.Transaction{t.base.Transactions[0].Clone()}
	all, groups, budget := t.all, t.groups, t.budget
	var indices []int
	if policy == "ancestor" {
		order := make([]int, len(all))
		for i := range order {
			order[i] = i
		}
		opts := greedy(all, order, budget)
		indices = opts[len(opts)-1].indices
	} else {
		states := []*state{{}}
		for _, group := range groups {
			states = combine(states, options(all, group, budget), budget)
		}
		for s := states[len(states)-1]; s != nil; s = s.prev {
			indices = append(indices, s.picked...)
		}
	}
	// Pool admission order always places parents before their children.
	sort.Ints(indices)
	info.Policy = policy
	info.Transactions = []ledger.Hash{}
	for _, i := range indices {
		e := all[i].entry
		b.Transactions = append(b.Transactions, e.Tx)
		info.Fees += e.Fee
		info.Transactions = append(info.Transactions, e.Tx.ID())
	}
	b.Transactions[0].Outputs[0].Amount += info.Fees
	b.Header.MerkleRoot = ledger.MerkleRoot(b.Transactions)
	info.Bytes = b.Size()
	return b, info
}
