package plan

import "github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/auditor"

// Кольори карти: найгірша проблема сторінки.
const (
	ToneGood   = "good"
	ToneLow    = "low"
	ToneMedium = "medium"
	ToneHigh   = "high"
)

// maxTiles — більше квадратів на картці вже не розрізнити.
const maxTiles = 260

// Tile — квадрат карти: на невеликому сайті одна сторінка, на великому кілька сусідніх.
type Tile struct {
	Tone string `json:"t"`
	// Share — частка сторінок квадрата з цією проблемою.
	Share float64 `json:"s,omitempty"`
}

// Legend — скільки сторінок кожного кольору.
type Legend struct {
	High   int `json:"high,omitempty"`
	Medium int `json:"medium,omitempty"`
	Low    int `json:"low,omitempty"`
	Good   int `json:"good,omitempty"`
}

func tone(priority string) string {
	switch priority {
	case "critical", "high":
		return ToneHigh
	case "medium":
		return ToneMedium
	}
	return ToneLow
}

var toneRank = map[string]int{ToneGood: 0, ToneLow: 1, ToneMedium: 2, ToneHigh: 3}

func tiles(sections []auditor.Section, fixes []Fix) ([]Tile, Legend) {
	var pages []int64
	for _, section := range sections {
		for _, page := range section.Pages {
			pages = append(pages, page.ID)
		}
	}
	worst := map[int64]string{}
	mark := func(page int64, level string) {
		if toneRank[level] > toneRank[worst[page]] {
			worst[page] = level
		}
	}
	for _, fix := range fixes {
		if fix.Group == Review {
			continue
		}
		targets := fix.targets
		// Файл із шаблону стоїть на всіх сторінках, хоча їхній перелік обмежено.
		if fix.site && fix.Once == "template" && fix.share >= 1 {
			targets = pages
		}
		for _, page := range targets {
			mark(page, tone(fix.Priority))
		}
	}
	size := max(1, (len(pages)+maxTiles-1)/maxTiles)
	var result []Tile
	var legend Legend
	for _, section := range sections {
		for start := 0; start < len(section.Pages); start += size {
			chunk := section.Pages[start:min(start+size, len(section.Pages))]
			best, same := ToneGood, 0
			for _, page := range chunk {
				level := worst[page.ID]
				if level == "" {
					level = ToneGood
				}
				switch level {
				case ToneHigh:
					legend.High++
				case ToneMedium:
					legend.Medium++
				case ToneLow:
					legend.Low++
				default:
					legend.Good++
				}
				if toneRank[level] > toneRank[best] {
					best, same = level, 0
				}
				if level == best {
					same++
				}
			}
			tile := Tile{Tone: best}
			if best != ToneGood && same < len(chunk) {
				tile.Share = float64(same) / float64(len(chunk))
			}
			result = append(result, tile)
		}
	}
	return result, legend
}
