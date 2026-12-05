// solarweb_scraper lädt Messdaten einer PV-Anlage aus Fronius Solar.web
// und speichert sie als CSV (15-Minuten-Werte).
//
// Nur Go-Standardbibliothek.
package main

import (
	"bufio"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"strings"
	"time"
	_ "time/tzdata" // Zeitzonen-Datenbank einbetten (unabhängig vom System)
)

const rawStep = 5 * time.Minute // Auflösung der Solar.web-Tagesdaten

func main() {
	var (
		user     = flag.String("user", os.Getenv("SOLARWEB_USER"), "Solar.web-Benutzer (E-Mail), Standard: $SOLARWEB_USER")
		password = flag.String("password", "", "Passwort (besser: $SOLARWEB_PASSWORD verwenden)")
		systemID = flag.String("system", os.Getenv("SOLARWEB_PVSYSTEM_ID"), "pvSystemId der Anlage (leer = automatisch ermitteln)")
		fromStr  = flag.String("from", "", "Startdatum YYYY-MM-DD (Standard: heute)")
		toStr    = flag.String("to", "", "Enddatum YYYY-MM-DD inklusive (Standard: = from)")
		outPath  = flag.String("out", "", "CSV-Datei (Standard: stdout). Existiert sie, werden nur neue Zeilen angehängt")
		interval = flag.Duration("interval", 15*time.Minute, "Aggregationsintervall (Vielfaches von 5m; 0 = 5-Minuten-Rohdaten)")
		tzName   = flag.String("tz", "Europe/Vienna", "Zeitzone der Anlage")
		watch    = flag.Bool("watch", false, "Dauerbetrieb: periodisch neue Werte abholen und anhängen")
		poll     = flag.Duration("poll", 15*time.Minute, "Abfrageintervall im -watch-Modus")
		partial  = flag.Bool("partial", false, "auch das noch laufende, unvollständige Intervall ausgeben")
	)
	flag.Usage = func() {
		fmt.Fprintf(flag.CommandLine.Output(), `Verwendung: %s [Optionen]

Lädt PV-Leistung, Batterie-Ladezustand sowie Einspeisung, Eigenverbrauch,
Gesamtverbrauch und Netzbezug (Leistung W und Energie kWh je Intervall)
aus Fronius Solar.web und schreibt sie als CSV.

Zugangsdaten über Umgebungsvariablen:
  export SOLARWEB_USER='name@example.com'
  export SOLARWEB_PASSWORD='...'

Beispiele:
  %[1]s -out pv.csv                          # heute
  %[1]s -from 2026-11-01 -to 2026-11-30 -out nov.csv
  %[1]s -watch -out pv.csv                   # alle 15 min neue Werte anhängen

Optionen:
`, os.Args[0])
		flag.PrintDefaults()
	}
	flag.Parse()
	log.SetFlags(log.LstdFlags)
	log.SetPrefix("solarweb: ")

	if *password == "" {
		*password = os.Getenv("SOLARWEB_PASSWORD")
	}
	if *interval < 0 || *interval%rawStep != 0 {
		log.Fatalf("-interval muss ein Vielfaches von %s sein", rawStep)
	}
	loc, err := time.LoadLocation(*tzName)
	if err != nil {
		log.Fatalf("Zeitzone %q: %v", *tzName, err)
	}

	today := truncDay(time.Now().In(loc))
	from, to := today, today
	if *fromStr != "" {
		if from, err = time.ParseInLocation("2006-01-02", *fromStr, loc); err != nil {
			log.Fatalf("-from: %v", err)
		}
		to = from
	}
	if *toStr != "" {
		if to, err = time.ParseInLocation("2006-01-02", *toStr, loc); err != nil {
			log.Fatalf("-to: %v", err)
		}
	}
	if to.Before(from) {
		log.Fatal("-to liegt vor -from")
	}

	c := NewClient(*user, *password)
	log.Printf("Anmeldung als %s …", *user)
	if err := c.Login(); err != nil {
		log.Fatal(err)
	}
	if *systemID == "" {
		if *systemID, err = c.FindPvSystemID(); err != nil {
			log.Fatal(err)
		}
	}
	log.Printf("Anlage: %s", *systemID)

	w, err := openOutput(*outPath, loc)
	if err != nil {
		log.Fatal(err)
	}
	defer w.Close()

	r := &runner{c: c, systemID: *systemID, loc: loc, interval: *interval, partial: *partial, out: w}

	if !*watch {
		for d := from; !d.After(to); d = d.AddDate(0, 0, 1) {
			if err := r.exportDay(d); err != nil {
				log.Fatalf("%s: %v", d.Format("2006-01-02"), err)
			}
		}
		return
	}

	// Dauerbetrieb
	stop := make(chan os.Signal, 1)
	signal.Notify(stop, os.Interrupt)
	ticker := time.NewTicker(*poll)
	defer ticker.Stop()
	for {
		now := time.Now().In(loc)
		// Kurz nach Mitternacht auch den Vortag nachziehen (Rest des letzten Tages).
		days := []time.Time{truncDay(now)}
		if w.last.IsZero() || w.last.Before(truncDay(now)) {
			days = append([]time.Time{truncDay(now).AddDate(0, 0, -1)}, days...)
		}
		for _, d := range days {
			if err := r.exportDay(d); err != nil {
				log.Printf("%s: %v", d.Format("2006-01-02"), err)
			}
		}
		select {
		case <-ticker.C:
		case <-stop:
			log.Print("beendet")
			return
		}
	}
}

func truncDay(t time.Time) time.Time {
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, t.Location())
}

type runner struct {
	c        *Client
	systemID string
	loc      *time.Location
	interval time.Duration
	partial  bool
	out      *csvOut
}

func (r *runner) fetch(d time.Time) ([]Sample, error) {
	s, err := r.c.FetchDay(r.systemID, d)
	if errors.Is(err, ErrNotAuthenticated) {
		log.Print("Sitzung abgelaufen – neue Anmeldung …")
		if err := r.c.Login(); err != nil {
			return nil, err
		}
		s, err = r.c.FetchDay(r.systemID, d)
	}
	return s, err
}

func (r *runner) exportDay(d time.Time) error {
	raw, err := r.fetch(d)
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	step := r.interval
	if step < rawStep {
		step = rawStep
	}
	rows := Aggregate(raw, step, r.loc)
	// Unvollständiges letztes Intervall weglassen (Daten treffen mit Verzögerung ein).
	if !r.partial {
		lastRaw := raw[len(raw)-1].Time
		dayEnd := d.AddDate(0, 0, 1)
		for len(rows) > 0 {
			end := rows[len(rows)-1].Time.Add(step)
			if !end.After(lastRaw.Add(rawStep)) || !time.Now().Before(dayEnd.Add(2*time.Hour)) {
				break
			}
			rows = rows[:len(rows)-1]
		}
	}
	n, err := r.out.write(rows)
	if err != nil {
		return err
	}
	log.Printf("%s: %d neue Zeilen", d.Format("2006-01-02"), n)
	return nil
}

// csvOut schreibt CSV-Zeilen und merkt sich den letzten Zeitstempel (Duplikate vermeiden).
type csvOut struct {
	f    *os.File
	w    *csv.Writer
	loc  *time.Location
	last time.Time
}

func header() []string {
	h := []string{"zeitstempel"}
	for _, c := range columns {
		h = append(h, c.Name)
	}
	return h
}

func openOutput(path string, loc *time.Location) (*csvOut, error) {
	o := &csvOut{loc: loc}
	if path == "" {
		o.w = csv.NewWriter(os.Stdout)
		return o, o.writeHeader()
	}
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, err
	}
	o.f = f
	last, hasHeader, err := lastTimestamp(f)
	if err != nil {
		f.Close()
		return nil, fmt.Errorf("%s lesen: %w", path, err)
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		f.Close()
		return nil, err
	}
	o.w = csv.NewWriter(f)
	o.last = last
	if !hasHeader {
		return o, o.writeHeader()
	}
	return o, nil
}

func lastTimestamp(f *os.File) (time.Time, bool, error) {
	var last time.Time
	hasHeader := false
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" {
			continue
		}
		ts, _, _ := strings.Cut(line, ",")
		if ts == "zeitstempel" {
			if want := strings.Join(header(), ","); line != want {
				return last, true, fmt.Errorf("Spalten der vorhandenen Datei passen nicht zur aktuellen Version\n  vorhanden: %s\n  erwartet:  %s\nBitte eine neue Ausgabedatei verwenden", line, want)
			}
			hasHeader = true
			continue
		}
		if t, err := time.Parse(time.RFC3339, ts); err == nil && t.After(last) {
			last = t
		}
	}
	return last, hasHeader, sc.Err()
}

func (o *csvOut) writeHeader() error {
	if err := o.w.Write(header()); err != nil {
		return err
	}
	o.w.Flush()
	return o.w.Error()
}

func (o *csvOut) write(rows []Row) (int, error) {
	n := 0
	for _, s := range rows {
		if !s.Time.After(o.last) {
			continue
		}
		rec := []string{s.Time.In(o.loc).Format(time.RFC3339)}
		for _, c := range columns {
			rec = append(rec, s.Value(c))
		}
		if err := o.w.Write(rec); err != nil {
			return n, err
		}
		o.last = s.Time
		n++
	}
	o.w.Flush()
	return n, o.w.Error()
}

func (o *csvOut) Close() error {
	o.w.Flush()
	if o.f != nil {
		return o.f.Close()
	}
	return nil
}
