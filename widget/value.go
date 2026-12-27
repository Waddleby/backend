package widget

import (
	"errors"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"time"
)

// Value is a time, an amount or a few words. A client formats it for the
// device, and decides when it is read what is "today" or "late".
type Value struct {
	Kind     string     `json:"kind"`
	At       *time.Time `json:"at,omitempty"`
	Date     string     `json:"date,omitempty"`
	Seconds  int        `json:"seconds,omitzero"`
	Meters   int        `json:"meters,omitzero"`
	Amount   string     `json:"amount,omitempty"`
	Currency string     `json:"currency,omitempty"`
	Number   *float64   `json:"number,omitempty"`
	Unit     string     `json:"unit,omitempty"`
	Digits   int        `json:"digits,omitzero"`
	Text     string     `json:"text,omitempty"`
}

func Time(at time.Time) *Value        { return &Value{Kind: "time", At: &at} }
func Date(day string) *Value          { return &Value{Kind: "date", Date: day} }
func Duration(d time.Duration) *Value { return &Value{Kind: "duration", Seconds: int(d.Seconds())} }
func Distance(meters int) *Value      { return &Value{Kind: "distance", Meters: meters} }
func Money(amount, currency string) *Value {
	return &Value{Kind: "money", Amount: amount, Currency: currency}
}
func Number(n float64, unit string, digits int) *Value {
	return &Value{Kind: "number", Number: &n, Unit: unit, Digits: digits}
}
func Words(text string) *Value { return &Value{Kind: "text", Text: text} }

var (
	decimal  = regexp.MustCompile(`^-?[0-9]{1,15}(\.[0-9]{1,6})?$`)
	currency = regexp.MustCompile(`^[A-Z]{3}$`)
)

func finite(n float64) bool { return !math.IsNaN(n) && math.Abs(n) <= 1e12 }

func (v *Value) clean() error {
	v.Text, v.Unit = line(v.Text, 60), line(v.Unit, 12)
	ok := false
	switch v.Kind {
	case "time":
		seconds(v.At)
		ok = v.At != nil && !v.At.IsZero()
	case "date":
		ok = civil(v.Date)
	case "duration":
		ok = v.Seconds >= 0
	case "distance":
		ok = v.Meters >= 0
	case "money":
		ok = decimal.MatchString(v.Amount) && currency.MatchString(v.Currency)
	case "number":
		ok = v.Number != nil && finite(*v.Number) && v.Digits >= 0 && v.Digits <= 6
	case "text":
		ok = v.Text != ""
	}
	if !ok {
		return errors.New("invalid value")
	}
	return nil
}

func civil(day string) bool { _, err := time.Parse(time.DateOnly, day); return err == nil }

func (v *Value) words(zone *time.Location) string {
	switch v.Kind {
	case "time":
		return v.At.In(zone).Format("Mon 2 Jan 15:04")
	case "date":
		d, _ := time.Parse(time.DateOnly, v.Date)
		return d.Format("Mon 2 Jan")
	case "duration":
		return minutes(v.Seconds)
	case "distance":
		return kilometers(v.Meters)
	case "money":
		return v.Currency + " " + v.Amount
	case "number":
		return Join(" ", strconv.FormatFloat(*v.Number, 'f', v.Digits, 64), v.Unit)
	}
	return v.Text
}

func minutes(seconds int) string {
	m := max(1, (seconds+30)/60)
	if m < 60 {
		return fmt.Sprintf("%d min", m)
	}
	if m%60 == 0 {
		return fmt.Sprintf("%d h", m/60)
	}
	return fmt.Sprintf("%d h %d min", m/60, m%60)
}

func kilometers(meters int) string {
	if meters < 950 {
		return fmt.Sprintf("%d m", meters)
	}
	return fmt.Sprintf("%.1f km", float64(meters)/1000)
}
