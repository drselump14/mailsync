package index

import (
	"context"
	"net/mail"
	"regexp"
	"sort"
	"strings"
)

type Address struct {
	Name, Email string
	Count       int
}

var addrRe = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)

func parseList(s string) []*mail.Address {
	if l, err := mail.ParseAddressList(s); err == nil {
		return l
	}
	var out []*mail.Address // fall back to bare addresses
	for _, a := range addrRe.FindAllString(s, -1) {
		out = append(out, &mail.Address{Address: a})
	}
	return out
}

// Addresses finds correspondents whose name or address contains q, most
// frequent first (for mail-client address completion).
func (x *Index) Addresses(ctx context.Context, q string, limit int) ([]Address, error) {
	q = strings.TrimSpace(q)
	if q == "" {
		return nil, nil
	}
	var sqlq string
	var args []any
	if short(q) {
		sqlq = `SELECT sender, recipients FROM docs WHERE sender LIKE ? ESCAPE '\' OR recipients LIKE ? ESCAPE '\'`
		args = []any{likeString(q), likeString(q)}
	} else {
		sqlq = `SELECT d.sender, d.recipients FROM fts JOIN docs d ON d.id = fts.rowid WHERE fts MATCH ?`
		args = []any{"{sender recipients} : " + ftsString(q)}
	}
	rows, err := x.db.QueryContext(ctx, sqlq, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	lq := strings.ToLower(q)
	byEmail := map[string]*Address{}
	names := map[string]map[string]int{}  // email -> name -> count
	spells := map[string]map[string]int{} // email -> spelling -> count
	for rows.Next() {
		var s, r string
		if err := rows.Scan(&s, &r); err != nil {
			return nil, err
		}
		for _, a := range append(parseList(s), parseList(r)...) {
			em := strings.ToLower(a.Address)
			if em == "" || !(strings.Contains(em, lq) || strings.Contains(strings.ToLower(a.Name), lq)) {
				continue
			}
			e := byEmail[em]
			if e == nil {
				e = &Address{Email: a.Address}
				byEmail[em] = e
			}
			e.Count++
			if spells[em] == nil {
				spells[em], names[em] = map[string]int{}, map[string]int{}
			}
			spells[em][a.Address]++
			if a.Name != "" {
				names[em][a.Name]++
			}
		}
	}
	// Display the most common name/spelling (ties: alphabetical) so the
	// result doesn't depend on row order.
	pick := func(m map[string]int) string {
		best, n := "", -1
		for k, c := range m {
			if c > n || (c == n && k < best) {
				best, n = k, c
			}
		}
		return best
	}
	out := make([]Address, 0, len(byEmail))
	for em, a := range byEmail {
		a.Email, a.Name = pick(spells[em]), pick(names[em])
		out = append(out, *a)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Count != out[j].Count {
			return out[i].Count > out[j].Count
		}
		return out[i].Email < out[j].Email
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out, rows.Err()
}
