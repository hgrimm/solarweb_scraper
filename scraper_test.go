package main

import (
	"os"
	"testing"
	"time"
)

func TestParseForms(t *testing.T) {
	body := `<html><body>
<form class="x" action="https://login.fronius.com/commonauth" method="post" id="loginForm">
  <input type="hidden" name="authenticators" value="SAMLSSOAuthenticator%3AFronius%20Login">
  <input type="hidden" name="tenantDomain" value="carbon.super">
  <input type="text" name="usernameUserInput" id="usernameUserInput" value="">
  <input id="username" name="username" type="hidden" value="null">
  <input type="password" id="password" name="password">
  <input type="hidden" name="sessionDataKey" value='abc-123'/>
</form>
<form method="post" action="https://www.solarweb.com/Account/ExternalLoginCallback">
  <input type="hidden" name="code" value="c0de"/>
  <input type="hidden" name="state" value="a&amp;b"/>
</form></body></html>`
	forms := parseForms(body)
	if len(forms) != 2 {
		t.Fatalf("got %d forms", len(forms))
	}
	f := forms[0]
	if f.ID != "loginForm" || f.Method != "POST" || f.Fields.Get("sessionDataKey") != "abc-123" {
		t.Errorf("login form falsch geparst: %+v", f)
	}
	if f.Fields.Get("authenticators") != "SAMLSSOAuthenticator%3AFronius%20Login" {
		t.Errorf("authenticators = %q", f.Fields.Get("authenticators"))
	}
	if f.onlyHidden() {
		t.Error("login form darf nicht als auto-submit gelten")
	}
	cb := forms[1]
	if !cb.onlyHidden() || cb.Fields.Get("state") != "a&b" || cb.Fields.Get("code") != "c0de" {
		t.Errorf("callback form falsch: %+v", cb)
	}
}

const chartJSON = `{"isPremiumFeature":true,"settings":{"series":[
 {"id":"25_xyz","name":"AmbientTempMean","yAxis":"°C","data":[[1796425200000,20]]},
 {"id":"107_AAAA","name":"PV Produktion","yAxis":"W","data":[[1796425200000,100],[1796425500000,200],[1796425800000,300],[1796426100000,null],[1796426400000,50]]},
 {"id":"350_AAAA","name":"State of charge combined | Batterie","yAxis":"%","data":[[1796425200000,10],[1796425500000,11],[1796425800000,12],[1796426100000,13]]},
 {"id":"105_AAAA","name":"Leistung vom Netz","yAxis":"kW","data":[[1796425200000,1.2],[1796425500000,2.4],[1796425800000,1.2]]},
 {"id":"101_AAAA","name":"Leistung ins Netz","yAxis":"W","data":[[1796425200000,1]]},
 {"id":"135_AAAA","name":"Leistung ins Netz","yAxis":"W","data":[[1796425200000,999]]},
 {"id":"101_BBBB","name":"Duplikat","yAxis":"W","data":[[1796425200000,555]]}
]}}`

func TestParseAndAggregate(t *testing.T) {
	s, err := parseAnalysisChart([]byte(chartJSON))
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 5 {
		t.Fatalf("got %d samples", len(s))
	}
	if s[0].Values[chFeedIn] != 1 {
		t.Errorf("Einspeisung: erste Serie je Kanal erwartet, got %v", s[0].Values[chFeedIn])
	}
	if s[1].Values[chFromGrid] != 2400 {
		t.Errorf("kW nicht in W umgerechnet: %v", s[1].Values[chFromGrid])
	}
	if _, ok := s[3].Values[chPV]; ok {
		t.Error("null-Wert sollte fehlen")
	}
	loc, _ := time.LoadLocation("Europe/Vienna")
	agg := Aggregate(s, 15*time.Minute, loc)
	if len(agg) != 2 {
		t.Fatalf("got %d buckets", len(agg))
	}
	if got := agg[0].Time.In(loc).Format("2006-01-02 15:04"); got != "2026-12-05 00:00" {
		t.Errorf("bucket start %s", got)
	}
	if agg[0].Mean[chPV] != 200 || agg[0].Mean[chSoC] != 11 || agg[0].Mean[chFromGrid] != 1600 {
		t.Errorf("Mittelwerte falsch: %v", agg[0].Mean)
	}
	// Netzbezug: (1200+2400+1200) W * 5 min = 400 Wh = 0.4 kWh
	if got := agg[0].Value(Column{Channel: chFromGrid, Kind: kindEnergy}); got != "0.4" {
		t.Errorf("netzbezug_kwh = %s, want 0.4", got)
	}
	// PV im 2. Intervall: nur ein Messpunkt (50 W * 5 min) = 0.0042 kWh (gerundet)
	if got := agg[1].Value(Column{Channel: chPV, Kind: kindEnergy}); got != "0.0042" {
		t.Errorf("pv kWh = %s", got)
	}
	if agg[1].Mean[chPV] != 50 || agg[1].Mean[chSoC] != 13 {
		t.Errorf("2. Intervall falsch: %v", agg[1].Mean)
	}
}

func TestUnknownUnit(t *testing.T) {
	_, err := parseAnalysisChart([]byte(`{"settings":{"series":[{"id":"107_A","name":"PV","yAxis":"GW","data":[[1,1]]}]}}`))
	if err == nil {
		t.Error("unbekannte Einheit muss Fehler liefern")
	}
}

func TestDerivedChannels(t *testing.T) {
	body := `{"settings":{"series":[
 {"id":"100_A","name":"Direkt verbraucht","yAxis":"W","data":[[1796425200000,300],[1796425500000,300]]},
 {"id":"104_A","name":"Leistung von der Batterie","yAxis":"kW","data":[[1796425200000,0.6]]},
 {"id":"102_A","name":"Leistung zur Batterie","yAxis":"W","data":[[1796425200000,1200]]},
 {"id":"249_A","name":"PV an Wattpilot","yAxis":"W","data":[[1796425200000,0]]},
 {"id":"250_A","name":"Batterie an Wattpilot","yAxis":"W","data":[[1796425200000,600]]},
 {"id":"251_A","name":"Netz an Wattpilot","yAxis":"kW","data":[[1796425200000,11.4],[1796425500000,11.4]]}
]}}`
	s, err := parseAnalysisChart([]byte(body))
	if err != nil {
		t.Fatal(err)
	}
	if s[0].Values[chSelfUse] != 900 || s[1].Values[chSelfUse] != 300 {
		t.Errorf("Eigenverbrauch = %v / %v", s[0].Values[chSelfUse], s[1].Values[chSelfUse])
	}
	if s[0].Values[chWattpilotTotal] != 12000 || s[1].Values[chWattpilotTotal] != 11400 {
		t.Errorf("Wattpilot = %v / %v", s[0].Values[chWattpilotTotal], s[1].Values[chWattpilotTotal])
	}
	loc, _ := time.LoadLocation("Europe/Vienna")
	r := Aggregate(s, 15*time.Minute, loc)[0]
	// (12000+11400) W * 5 min = 1950 Wh
	if got := r.Value(Column{Channel: chWattpilotTotal, Kind: kindEnergy}); got != "1.95" {
		t.Errorf("wattpilot_gesamt_kwh = %s", got)
	}
	// Direkt verbraucht laut Solar.web: 100 − 249
	s2, _ := parseAnalysisChart([]byte(`{"settings":{"series":[
 {"id":"100_A","name":"Direkt verbraucht","yAxis":"W","data":[[1796425200000,3000]]},
 {"id":"249_A","name":"PV an Wattpilot","yAxis":"kW","data":[[1796425200000,1.8]]}]}}`))
	if v := s2[0].Values[chDirectHouse]; v != 1200 {
		t.Errorf("direkt_verbraucht (ohne Wattpilot) = %v, want 1200", v)
	}
	// 1200 W * 5 min = 100 Wh
	if got := r.Value(Column{Channel: chToBattery, Kind: kindEnergy}); got != "0.1" {
		t.Errorf("batterie_gespeichert_kwh = %s", got)
	}
	// (900+300) W * 5 min = 100 Wh
	if got := r.Value(Column{Channel: chSelfUse, Kind: kindEnergy}); got != "0.1" {
		t.Errorf("eigenverbrauch_kwh = %s", got)
	}
}

func TestHeaderMismatch(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "*.csv")
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("zeitstempel,alte_spalte\n2026-12-05T00:00:00+01:00,1\n")
	f.Seek(0, 0)
	if _, _, err := lastTimestamp(f); err == nil {
		t.Error("abweichende Kopfzeile muss Fehler liefern")
	}
}

func TestNegativeClamped(t *testing.T) {
	s, err := parseAnalysisChart([]byte(`{"settings":{"series":[
 {"id":"100_A","name":"Direkt verbraucht","yAxis":"W","data":[[1796425200000,100],[1796425500000,100],[1796425800000,100]]},
 {"id":"249_A","name":"PV an Wattpilot","yAxis":"W","data":[[1796425200000,500],[1796425500000,-12],[1796425800000,0]]}]}}`))
	if err != nil {
		t.Fatal(err)
	}
	loc, _ := time.LoadLocation("Europe/Vienna")
	r := Aggregate(s, 15*time.Minute, loc)[0]
	// 100−249: (−400 + 112 + 100) W -> negativ -> 0
	if got := r.Value(Column{Channel: chDirectHouse, Kind: kindEnergy}); got != "0" {
		t.Errorf("direkt_verbraucht_kwh = %s, want 0", got)
	}
	if got := r.Value(Column{Channel: chDirectHouse, Kind: kindMean}); got != "0" {
		t.Errorf("Mittelwert = %s, want 0", got)
	}
	// 249: (500 − 12 + 0) W * 5 min = 40,67 Wh -> positiv bleibt erhalten
	if got := r.Value(Column{Channel: chWattpilotPV, Kind: kindEnergy}); got != "0.0407" {
		t.Errorf("wattpilot_kwh = %s", got)
	}
}
