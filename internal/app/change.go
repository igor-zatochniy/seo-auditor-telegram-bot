package app

import (
	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
)

// change — що планова перевірка знайшла нового порівняно з тим, що чат уже бачив.
type change struct {
	fresh  []plan.Fix
	closed []plan.Fix
}

// comparable: з меншої частини сайту не видно, чи проблему справді закрито.
const comparableShare = 0.9

// compare повертає nil, якщо писати немає про що. exact — у now уже позначено нове
// відносно саме цього попереднього аудиту.
func compare(before, now *plan.Result, exact bool) *change {
	found := &change{}
	had, has := map[string]bool{}, map[string]bool{}
	for _, fix := range before.Fixes {
		had[fix.ID] = true
	}
	for _, fix := range now.Fixes {
		has[fix.ID] = true
		serious := fix.Priority == "critical" || fix.Priority == "high"
		if exact && fix.Group == plan.Fresh || !exact && serious && !had[fix.ID] {
			found.fresh = append(found.fresh, fix)
		}
	}
	if float64(now.Pages) >= comparableShare*float64(before.Pages) && (!now.Partial || before.Partial) {
		for _, fix := range before.Fixes {
			// Зниклі сторінки — не окрема перевірка, а нове в кількох одразу: наступного разу їх уже не «закрито».
			if !has[fix.ID] && fix.Key != "gone" && fix.Group != plan.Small {
				found.closed = append(found.closed, fix)
			}
		}
	}
	better := before.Score != nil && now.Score != nil && plan.Whole(*now.Score) > plan.Whole(*before.Score)
	if len(found.fresh) == 0 && (len(found.closed) == 0 || !better) {
		return nil
	}
	return found
}

func (c *change) title() string {
	switch {
	case len(c.fresh) == 0:
		return "Закрито " + plan.Count(len(c.closed), "правку", "правки", "правок")
	case c.fresh[0].Key == "gone":
		n := c.fresh[0].Count
		return plan.Count(n, "сторінка перестала", "сторінки перестали", "сторінок перестали") + " відкриватися"
	case len(c.fresh) == 1:
		return "Нове: " + lowerFirst(c.fresh[0].Title)
	}
	return "Нових проблем: " + plan.Number(len(c.fresh))
}
