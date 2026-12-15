// Package mining selects valid transaction packages and assembles PoW candidates.
package mining

import (
	"context"
	"errors"
	"math"
	"math/bits"
	"sort"
	"time"
	"utxochain/internal/ledger"
	"utxochain/internal/mempool"
)

const exactClusterLimit = 8

type item struct {
	entry     mempool.Entry
	id        ledger.Hash
	cost      int
	parents   []int
	ancestors []uint64 // inclusive, in pool admission order
}

func (it *item) includes(j int) bool {
	return it.ancestors[j/64]&(uint64(1)<<uint(j%64)) != 0
}

type choice struct {
	indices []int
	size    int
	fee     int64
}

func items(ctx context.Context, entries []mempool.Entry) ([]item, [][]int, error) {
	all := make([]item, len(entries))
	index := map[ledger.Hash]int{}
	neighbors := make([][]int, len(entries))
	for i, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		all[i].id = e.Tx.ID()
		index[all[i].id] = i
	}
	for i, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		// Pool admission places every parent before its children. A union
		// counts shared ancestors only once even across multiple paths.
		members := make([]uint64, (len(entries)+63)/64)
		members[i/64] = uint64(1) << uint(i%64)
		all[i].entry = e
		all[i].cost = 8 + e.Tx.Size()
		all[i].ancestors = members
		seen := map[int]bool{}
		for _, in := range e.Tx.Inputs {
			if j, ok := index[in.Previous.TxID]; ok && !seen[j] {
				seen[j] = true
				all[i].parents = append(all[i].parents, j)
				for k, word := range all[j].ancestors {
					members[k] |= word
				}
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
	return all, groups, nil
}
func denser(a, b choice) bool {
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

// Each package starts with the transaction and every distinct ancestor.
// Subtract each selected member exactly once from all packages containing it.
func greedy(ctx context.Context, all []item, group []int, budget int) ([]choice, error) {
	remaining := make([]choice, len(all))
	for _, i := range group {
		for _, j := range group {
			if all[i].includes(j) {
				remaining[i].size += all[j].cost
				remaining[i].fee += all[j].entry.Fee
			}
		}
	}
	out := []choice{{}}
	current := choice{indices: make([]int, 0, len(group))}
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		best := -1
		for _, i := range group {
			pkg := remaining[i]
			if pkg.size > 0 && current.size+pkg.size <= budget && (best < 0 || denser(pkg, remaining[best])) {
				best = i
			}
		}
		if best < 0 {
			break
		}
		current.size += remaining[best].size
		current.fee += remaining[best].fee
		for _, j := range group {
			if remaining[j].size == 0 || !all[best].includes(j) {
				continue
			}
			current.indices = append(current.indices, j)
			for _, i := range group {
				if all[i].includes(j) {
					remaining[i].size -= all[j].cost
					remaining[i].fee -= all[j].entry.Fee
				}
			}
		}
		// These prefixes share one append-only order until selection is complete.
		out = append(out, current)
	}
	return out, nil
}
func options(ctx context.Context, all []item, group []int, budget int) ([]choice, error) {
	if len(group) > exactClusterLimit {
		return greedy(ctx, all, group, budget)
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
	return out, nil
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
func combine(ctx context.Context, states []*state, opts []choice, budget int, bySize map[int]state) ([]*state, error) {
	clear(bySize)
	for _, prev := range states {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		for _, o := range opts {
			size := prev.size + o.size
			if size > budget {
				continue
			}
			fee := prev.fee + o.fee
			n := prev.count + len(o.indices)
			old, found := bySize[size]
			if !found || better(fee, n, old.fee, old.count) {
				bySize[size] = state{fee, n, size, prev, o.indices}
			}
		}
	}
	sizes := make([]int, 0, len(bySize))
	for s := range bySize {
		sizes = append(sizes, s)
	}
	sort.Ints(sizes)
	// All candidates have been scored. Keep only winning links and skip
	// the empty option when reconstructing the selected packages.
	out := states[:0]
	for _, s := range sizes {
		v := bySize[s]
		if len(out) == 0 || better(v.fee, v.count, out[len(out)-1].fee, out[len(out)-1].count) {
			if len(v.picked) == 0 {
				out = append(out, v.prev)
			} else {
				winner := v
				out = append(out, &winner)
			}
		}
	}
	return out, nil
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
	return BuildContext(context.Background(), parent, entries, address, policy, capacity)
}

func PreviewContext(ctx context.Context, parent ledger.Header, entries []mempool.Entry, address, policy string, capacity int) (Preview, error) {
	t, err := prepare(ctx, parent, entries, address, policy, capacity)
	if err != nil {
		return Preview{}, err
	}
	_, info, err := t.pick(ctx, policy)
	return info, err
}

func (t template) pick(ctx context.Context, policy string) ([]int, Preview, error) {
	indices, info, err := t.selectTransactions(ctx, policy)
	if err != nil {
		return nil, Preview{}, err
	}
	if policy == "cluster" && t.needsBaseline() {
		alt, ancestor, err := t.selectTransactions(ctx, "ancestor")
		if err != nil {
			return nil, Preview{}, err
		}
		if preferred(ancestor, info).Policy == "ancestor" {
			indices, info = alt, ancestor
		}
	}
	return indices, info, nil
}

func BuildContext(ctx context.Context, parent ledger.Header, entries []mempool.Entry, address, policy string, capacity int) (ledger.Block, Preview, error) {
	t, err := prepare(ctx, parent, entries, address, policy, capacity)
	if err != nil {
		return t.base, Preview{}, err
	}
	indices, info, err := t.pick(ctx, policy)
	if err != nil {
		return ledger.Block{}, Preview{}, err
	}
	// Build the Merkle tree only for the winning template.
	b := t.base
	b.Transactions = make([]ledger.Transaction, 1, len(indices)+1)
	b.Transactions[0] = t.base.Transactions[0].Clone()
	b.Transactions[0].Outputs[0].Amount += info.Fees
	for _, i := range indices {
		b.Transactions = append(b.Transactions, t.all[i].entry.Tx)
	}
	b.Header.MerkleRoot = ledger.MerkleRoot(b.Transactions)
	if err := ctx.Err(); err != nil {
		return ledger.Block{}, Preview{}, err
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

func prepare(ctx context.Context, parent ledger.Header, entries []mempool.Entry, address, policy string, capacity int) (template, error) {
	var t template
	if err := ctx.Err(); err != nil {
		return t, err
	}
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
	var err error
	t.all, t.groups, err = items(ctx, entries)
	return t, err
}

func (t template) selectTransactions(ctx context.Context, policy string) ([]int, Preview, error) {
	var info Preview
	if err := ctx.Err(); err != nil {
		return nil, info, err
	}
	all, groups, budget := t.all, t.groups, t.budget
	var indices []int
	if policy == "ancestor" {
		order := make([]int, len(all))
		for i := range order {
			order[i] = i
		}
		opts, err := greedy(ctx, all, order, budget)
		if err != nil {
			return nil, info, err
		}
		indices = opts[len(opts)-1].indices
	} else {
		states := []*state{{}}
		bySize := make(map[int]state)
		for _, group := range groups {
			opts, err := options(ctx, all, group, budget)
			if err != nil {
				return nil, info, err
			}
			states, err = combine(ctx, states, opts, budget, bySize)
			if err != nil {
				return nil, info, err
			}
		}
		for s := states[len(states)-1]; s != nil; s = s.prev {
			indices = append(indices, s.picked...)
		}
	}
	// Pool admission order always places parents before their children.
	sort.Ints(indices)
	info.Policy = policy
	// The fixed-width reward amount does not change the base block's size.
	info.Bytes = t.base.Size()
	info.Transactions = make([]ledger.Hash, 0, len(indices))
	for _, i := range indices {
		info.Fees += all[i].entry.Fee
		info.Bytes += all[i].cost
		info.Transactions = append(info.Transactions, all[i].id)
	}
	if err := ctx.Err(); err != nil {
		return nil, Preview{}, err
	}
	return indices, info, nil
}
