package pricing

import (
	"sort"
	"sync/atomic"
)

// OfficialPricingURL is the machine-readable OpenAI API price page.
// Only its flagship Standard and Fast tables are applied.
const OfficialPricingURL = "https://developers.openai.com/api/docs/pricing.md"

type officialCatalog struct {
	id         string
	rates      map[string]ModelSchedule
	sortedKeys []string
}

func buildOfficialCatalog(id string, rates map[string]ModelSchedule) *officialCatalog {
	cloned := cloneRates(rates)
	keys := make([]string, 0, len(cloned))
	for key := range cloned {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(i, j int) bool {
		if len(keys[i]) != len(keys[j]) {
			return len(keys[i]) > len(keys[j])
		}
		return keys[i] < keys[j]
	})
	return &officialCatalog{id: id, rates: cloned, sortedKeys: keys}
}

var currentCatalog atomic.Pointer[officialCatalog]

func init() {
	currentCatalog.Store(compiledCatalog())
}

func compiledCatalog() *officialCatalog {
	return buildOfficialCatalog(ScheduleID, officialRates)
}

func activeCatalog() *officialCatalog {
	return currentCatalog.Load()
}

// ActiveSchedules returns the active official schedule ID and a defensive copy of its model rates.
func ActiveSchedules() (string, map[string]ModelSchedule) {
	cat := activeCatalog()
	if cat == nil {
		return "", map[string]ModelSchedule{}
	}
	return cat.id, cloneRates(cat.rates)
}

// UseOfficialCatalog replaces the in-memory schedule used for estimates.
// An empty catalog is rejected so a bad sync cannot wipe the last good table.
func UseOfficialCatalog(id string, rates map[string]ModelSchedule) error {
	if id == "" || len(rates) == 0 {
		return errEmptyCatalog
	}
	currentCatalog.Store(buildOfficialCatalog(id, rates))
	return nil
}

// ResetOfficialCatalog restores the compiled seed. Tests use it to avoid
// leaking a synced table into later cases.
func ResetOfficialCatalog() {
	currentCatalog.Store(compiledCatalog())
}

func cloneRates(rates map[string]ModelSchedule) map[string]ModelSchedule {
	out := make(map[string]ModelSchedule, len(rates))
	for model, schedule := range rates {
		out[model] = cloneSchedule(schedule)
	}
	return out
}

func cloneSchedule(schedule ModelSchedule) ModelSchedule {
	schedule.Standard.Long = cloneTokenRates(schedule.Standard.Long)
	if schedule.Fast != nil {
		fast := *schedule.Fast
		fast.Long = cloneTokenRates(schedule.Fast.Long)
		schedule.Fast = &fast
	}
	return schedule
}

func cloneTokenRates(rates *TokenRates) *TokenRates {
	if rates == nil {
		return nil
	}
	copy := *rates
	return &copy
}
