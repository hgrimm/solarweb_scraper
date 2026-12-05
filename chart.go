package main

import (
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Kanal-IDs aus /Chart/GetAnalysisChart (Präfix der Serien-ID "<kanal>_<gerät>").
// Leistungskanäle liefert Solar.web je nach Größenordnung in W, kW oder MW
// (Feld "yAxis"); beim Einlesen wird alles auf W normiert.
const (
	chPV           = 107 // Energiebilanz gesamt | PV Produktion
	chSoC          = 350 // State of charge combined | Batterie [%]
	chFeedIn       = 101 // Energiebilanz gesamt | Leistung ins Netz
	chDirectUse    = 100 // Energiebilanz gesamt | Direkt verbraucht
	chConsumption  = 99  // Energiebilanz gesamt | Verbrauch
	chFromGrid     = 105 // Energiebilanz gesamt | Leistung vom Netz
	chToBattery    = 102 // Energiebilanz gesamt | Leistung zur Batterie (= Energie in Batterie gespeichert)
	chFromBattery  = 104 // Energiebilanz gesamt | Leistung von der Batterie
	chWattpilotPV  = 249 // Energiebilanz Wattpilot | Leistung von PV an Wattpilot
	chWattpilotBat = 250 // Energiebilanz Wattpilot | Leistung von Batterie an Wattpilot
	chWattpilotNet = 251 // Energiebilanz Wattpilot | Leistung vom Netz an Wattpilot
)

// Abgeleitete Kanäle (negative IDs, kollidieren nicht mit Solar.web-Kanälen):
// gewichtete Summe der Quellkanäle je Messzeitpunkt.
//
// Achtung: Der Rohkanal 100 "Direkt verbraucht" enthält auch den PV-Strom an den
// Wattpilot. Die Solar.web-Energiebilanz (Ansicht Produktion) weist diesen Anteil
// separat als "Energie Wattpilot" aus und zieht ihn von "Direkt verbraucht" ab.
// Geprüft mit August 2026: 351,34 − 78,09 = 273,25 kWh (Solar.web: 273,95 kWh).
const (
	chSelfUse        = -1 // Eigenverbrauch = Direkt verbraucht (roh) + Leistung von der Batterie
	chWattpilotTotal = -2 // Wattpilot gesamt = PV + Batterie + Netz an Wattpilot
	chDirectHouse    = -3 // Direkt verbraucht laut Solar.web-Energiebilanz = 100 − 249
)

type term struct {
	ch     int
	weight float64
}

var derived = map[int][]term{
	chSelfUse:        {{chDirectUse, 1}, {chFromBattery, 1}},
	chWattpilotTotal: {{chWattpilotPV, 1}, {chWattpilotBat, 1}, {chWattpilotNet, 1}},
	chDirectHouse:    {{chDirectUse, 1}, {chWattpilotPV, -1}},
}

type columnKind int

const (
	kindMean   columnKind = iota // Mittelwert im Intervall (Leistung W, Ladezustand %)
	kindEnergy                   // Energie im Intervall [kWh] = Σ P·Δt
)

// Column beschreibt eine CSV-Spalte.
type Column struct {
	Name    string
	Channel int
	Kind    columnKind
}

var columns = []Column{
	{"pv_leistung_w", chPV, kindMean},
	{"batterie_ladezustand_pct", chSoC, kindMean},
	{"einspeisung_netz_w", chFeedIn, kindMean},
	{"eigenverbrauch_w", chSelfUse, kindMean},
	{"gesamtverbrauch_w", chConsumption, kindMean},
	{"netzbezug_w", chFromGrid, kindMean},
	{"einspeisung_netz_kwh", chFeedIn, kindEnergy},
	{"eigenverbrauch_kwh", chSelfUse, kindEnergy},
	{"direkt_verbraucht_kwh", chDirectHouse, kindEnergy},
	{"batterie_gespeichert_kwh", chToBattery, kindEnergy},
	{"gesamtverbrauch_kwh", chConsumption, kindEnergy},
	{"netzbezug_kwh", chFromGrid, kindEnergy},
	{"wattpilot_kwh", chWattpilotPV, kindEnergy}, // = Solar.web "Energie Wattpilot" (PV-Anteil)
	{"wattpilot_gesamt_kwh", chWattpilotTotal, kindEnergy},
	{"wattpilot_batterie_kwh", chWattpilotBat, kindEnergy},
	{"wattpilot_netz_kwh", chWattpilotNet, kindEnergy},
}

type analysisChart struct {
	Settings struct {
		Series []struct {
			ID    string       `json:"id"`
			Name  string       `json:"name"`
			YAxis string       `json:"yAxis"`
			Data  [][]*float64 `json:"data"`
		} `json:"series"`
	} `json:"settings"`
}

// Sample ist ein Messzeitpunkt (5-Minuten-Raster) mit Werten je Kanal;
// Leistungen in W, Ladezustand in %.
type Sample struct {
	Time   time.Time
	Values map[int]float64
}

// Row ist ein aggregiertes Intervall.
type Row struct {
	Time   time.Time       // Intervallbeginn
	Mean   map[int]float64 // Mittelwerte je Kanal
	Energy map[int]float64 // Energie je Kanal in kWh
}

// FetchDay lädt die Tagesdaten (5-Minuten-Auflösung) für einen Kalendertag.
func (c *Client) FetchDay(systemID string, day time.Time) ([]Sample, error) {
	q := url.Values{}
	q.Set("pvSystemId", systemID)
	q.Set("year", strconv.Itoa(day.Year()))
	q.Set("month", strconv.Itoa(int(day.Month())))
	q.Set("day", strconv.Itoa(day.Day()))
	q.Set("interval", "day")
	q.Set("compareView", "false")
	q.Set("kwhkwpView", "false")
	q.Set("_", strconv.FormatInt(time.Now().UnixMilli(), 10))
	body, err := c.getJSON("/Chart/GetAnalysisChart", q)
	if err != nil {
		return nil, err
	}
	return parseAnalysisChart(body)
}

// unitFactor rechnet die Einheit einer Serie in W um (bzw. 1 für %).
func unitFactor(unit string) (float64, error) {
	switch strings.TrimSpace(unit) {
	case "W", "%", "":
		return 1, nil
	case "kW":
		return 1e3, nil
	case "MW":
		return 1e6, nil
	}
	return 0, fmt.Errorf("unbekannte Einheit %q", unit)
}

func parseAnalysisChart(body []byte) ([]Sample, error) {
	var ac analysisChart
	if err := json.Unmarshal(body, &ac); err != nil {
		return nil, fmt.Errorf("Antwort nicht lesbar: %w", err)
	}
	wanted := map[int]bool{}
	for _, col := range columns {
		wanted[col.Channel] = true
		for _, src := range derived[col.Channel] {
			wanted[src.ch] = true
		}
	}
	byTime := map[int64]*Sample{}
	found := map[int]bool{}
	for _, s := range ac.Settings.Series {
		chStr, _, _ := strings.Cut(s.ID, "_")
		ch, err := strconv.Atoi(chStr)
		if err != nil || !wanted[ch] || found[ch] {
			continue // erste Serie je Kanal gewinnt (z. B. Duplikate 101/135)
		}
		factor, err := unitFactor(s.YAxis)
		if err != nil {
			return nil, fmt.Errorf("Kanal %d (%s): %w", ch, s.Name, err)
		}
		found[ch] = true
		for _, p := range s.Data {
			if len(p) < 2 || p[0] == nil || p[1] == nil {
				continue
			}
			ms := int64(*p[0])
			smp := byTime[ms]
			if smp == nil {
				smp = &Sample{Time: time.UnixMilli(ms), Values: map[int]float64{}}
				byTime[ms] = smp
			}
			smp.Values[ch] = *p[1] * factor
		}
	}
	if len(found) == 0 {
		return nil, fmt.Errorf("keine der erwarteten Datenkanäle in der Antwort gefunden (%d Serien)", len(ac.Settings.Series))
	}
	out := make([]Sample, 0, len(byTime))
	for _, s := range byTime {
		for dch, terms := range derived {
			sum, has := 0.0, false
			for _, t := range terms {
				if v, ok := s.Values[t.ch]; ok {
					sum += t.weight * v
					has = true
				}
			}
			if has {
				s.Values[dch] = sum
			}
		}
		out = append(out, *s)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Time.Before(out[j].Time) })
	return out, nil
}

// Aggregate fasst die 5-Minuten-Werte zu Intervallen zusammen:
// Mittelwert je Kanal sowie Energie [kWh] = Σ P[W] · 5 min / 1000.
// Fehlende Messpunkte tragen keine Energie bei (wie in den Solar.web-Tagessummen).
// Negative Intervallwerte werden auf 0 gesetzt.
// Der Zeitstempel eines Intervalls ist dessen Beginn.
func Aggregate(samples []Sample, interval time.Duration, loc *time.Location) []Row {
	if interval < rawStep {
		interval = rawStep
	}
	type acc struct {
		sum map[int]float64
		n   map[int]int
	}
	buckets := map[int64]*acc{}
	var keys []int64
	for _, s := range samples {
		t := s.Time.In(loc)
		// Intervall relativ zur lokalen Mitternacht berechnen (korrekt auch bei Zeitzonen mit Versatz).
		mid := time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, loc)
		start := mid.Add(t.Sub(mid).Truncate(interval)).UnixMilli()
		b := buckets[start]
		if b == nil {
			b = &acc{sum: map[int]float64{}, n: map[int]int{}}
			buckets[start] = b
			keys = append(keys, start)
		}
		for ch, v := range s.Values {
			b.sum[ch] += v
			b.n[ch]++
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i] < keys[j] })
	out := make([]Row, 0, len(keys))
	for _, k := range keys {
		b := buckets[k]
		r := Row{Time: time.UnixMilli(k), Mean: map[int]float64{}, Energy: map[int]float64{}}
		for ch, sum := range b.sum {
			// Negative Werte (Messrauschen bzw. nicht synchrone Kanäle bei
			// abgeleiteten Differenzen) sind physikalisch unsinnig -> 0.
			r.Mean[ch] = math.Max(0, sum/float64(b.n[ch]))
			r.Energy[ch] = math.Max(0, sum*rawStep.Hours()/1000)
		}
		out = append(out, r)
	}
	return out
}

// Value liefert den CSV-Wert einer Spalte als Text ("" = kein Wert).
func (r Row) Value(c Column) string {
	switch c.Kind {
	case kindEnergy:
		v, ok := r.Energy[c.Channel]
		return formatValue(v, ok, 4)
	default:
		v, ok := r.Mean[c.Channel]
		return formatValue(v, ok, 2)
	}
}

func formatValue(v float64, ok bool, decimals int) string {
	if !ok || math.IsNaN(v) {
		return ""
	}
	p := math.Pow(10, float64(decimals))
	v = math.Round(v*p) / p
	if v == 0 {
		v = 0 // -0 vermeiden
	}
	return strconv.FormatFloat(v, 'f', -1, 64)
}
