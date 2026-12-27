package app

import (
	"fmt"
	"time"
	_ "time/tzdata" // у мінімальному образі Docker немає бази часових поясів

	"github.com/igor-zatochniy/seo-auditor-telegram-bot/internal/plan"
)

var kyiv = func() *time.Location {
	location, err := time.LoadLocation("Europe/Kyiv")
	if err != nil {
		return time.FixedZone("Kyiv", 2*60*60)
	}
	return location
}()

var months = [...]string{"січня", "лютого", "березня", "квітня", "травня", "червня", "липня", "серпня", "вересня", "жовтня", "листопада", "грудня"}

func day(at time.Time) string {
	at = at.In(kyiv)
	return fmt.Sprintf("%d %s", at.Day(), months[at.Month()-1])
}

func clock(at time.Time) string { return at.In(kyiv).Format("15:04") }

// moment називає час коротко: сьогодні — лише годину, раніше — ще й день.
func moment(at, now time.Time) string {
	if sameDay(at, now) {
		return clock(at)
	}
	return day(at) + ", " + clock(at)
}

func sameDay(a, b time.Time) bool {
	return a.In(kyiv).Format(time.DateOnly) == b.In(kyiv).Format(time.DateOnly)
}

// lasted — тривалість словами: 26 хвилин, 3 години, 2 дні.
func lasted(d time.Duration) string {
	switch {
	case d < 90*time.Minute:
		return plan.Count(max(1, int(d.Round(time.Minute)/time.Minute)), "хвилину", "хвилини", "хвилин")
	case d < 36*time.Hour:
		return plan.Count(int(d.Round(time.Hour)/time.Hour), "годину", "години", "годин")
	}
	return plan.Count(int(d.Round(24*time.Hour)/(24*time.Hour)), "день", "дні", "днів")
}

const (
	nightStart = 23
	nightEnd   = 7
	// Повну перевірку робимо в понеділок до початку робочого дня.
	fullCheckHour = 7
)

func night(now time.Time) bool {
	hour := now.In(kyiv).Hour()
	return hour >= nightStart || hour < nightEnd
}

// nextMonday — найближчий понеділок. Сайти розкладено по хвилинах, щоб вони не стали в чергу разом.
func nextMonday(now time.Time, site int64) time.Time {
	local := now.In(kyiv)
	days := (int(time.Monday) - int(local.Weekday()) + 7) % 7
	at := time.Date(local.Year(), local.Month(), local.Day()+days, fullCheckHour, int(site%60), 0, 0, kyiv)
	if !at.After(now) {
		at = time.Date(at.Year(), at.Month(), at.Day()+7, fullCheckHour, int(site%60), 0, 0, kyiv)
	}
	return at
}
