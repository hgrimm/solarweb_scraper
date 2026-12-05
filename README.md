# solarweb_scraper

CLI-Werkzeug (nur Go-Standardbibliothek), das die Messdaten einer PV-Anlage aus
[Fronius Solar.web](https://www.solarweb.com/) lädt und als CSV im 15-Minuten-Raster speichert:
Leistung (W), Batterie-Ladezustand (%) und Energie (kWh) je Intervall.

## Build und Test

```sh
go build -o solarweb_scraper .
go test ./...
```

## Verwendung

```sh
export SOLARWEB_USER='name@example.com'
export SOLARWEB_PASSWORD='…'

./solarweb_scraper -out pv.csv                                 # heutiger Tag
./solarweb_scraper -from 2026-08-01 -to 2026-08-31 -out aug.csv  # Zeitraum
./solarweb_scraper -watch -out pv.csv                          # Dauerbetrieb: alle 15 min neue Werte anhängen
```

Existiert die CSV-Datei bereits, werden nur Zeilen angehängt, die neuer als der letzte Eintrag sind.
Das macht wiederholte Aufrufe, z. B. per cron alle 15 Minuten, unproblematisch.
Bereits vorhandene Zeitstempel werden nicht neu geschrieben. Für eine Neuberechnung bitte eine neue Datei angeben.
Passt die Kopfzeile einer vorhandenen Datei nicht zur aktuellen Spaltenliste (z. B. nach einem Update des Tools),
bricht das Tool ab, statt Spalten zu vermischen.

| Option | Bedeutung | Standard |
|---|---|---|
| `-user` | Solar.web-Benutzer (E-Mail) | `$SOLARWEB_USER` |
| `-password` | Passwort (besser die Umgebungsvariable verwenden) | `$SOLARWEB_PASSWORD` |
| `-system` | pvSystemId der Anlage | `$SOLARWEB_PVSYSTEM_ID`, sonst automatisch ermittelt |
| `-from` / `-to` | Zeitraum `YYYY-MM-DD` (inklusive) | heute |
| `-out` | CSV-Datei | stdout |
| `-interval` | Aggregationsintervall, Vielfaches von 5m (`0` = 5-Minuten-Rohdaten) | `15m` |
| `-tz` | Zeitzone der Anlage | `Europe/Vienna` |
| `-watch` | Dauerbetrieb: periodisch neue Werte anhängen (nach Mitternacht wird der Vortag vervollständigt) | aus |
| `-poll` | Abfrageintervall im `-watch`-Modus | `15m` |
| `-partial` | auch das noch laufende, unvollständige Intervall ausgeben | aus |

## CSV-Spalten

| Spalte | Bedeutung | Quelle in Solar.web (Kanal-ID) |
|---|---|---|
| `zeitstempel` | Beginn des Intervalls (RFC 3339, Anlagen-Zeitzone) | |
| `pv_leistung_w` | mittlere PV-Leistung | PV Produktion (107) |
| `batterie_ladezustand_pct` | mittlerer Ladezustand | State of charge combined (350) |
| `einspeisung_netz_w` / `_kwh` | Einspeisung ins Netz | Leistung ins Netz (101) |
| `eigenverbrauch_w` / `_kwh` | verbrauchte eigene Energie = direkt verbraucht (inkl. Wattpilot) + aus Batterie bezogen | 100 + 104 |
| `direkt_verbraucht_kwh` | PV-Strom, der sofort im Haus verbraucht wurde (ohne Wattpilot), wie in der Solar.web-Energiebilanz | 100 − 249 |
| `batterie_gespeichert_kwh` | Energie in Batterie gespeichert | Leistung zur Batterie (102) |
| `gesamtverbrauch_w` / `_kwh` | gesamter Verbrauch (inkl. Wattpilot) | Verbrauch (99) |
| `netzbezug_w` / `_kwh` | Bezug aus dem Netz | Leistung vom Netz (105) |
| `wattpilot_kwh` | „Energie Wattpilot“ wie in der Solar.web-Energiebilanz = PV-Strom an den Wattpilot | Leistung von PV an Wattpilot (249) |
| `wattpilot_gesamt_kwh` | gesamte Ladeenergie Wattpilot (PV + Batterie + Netz) | 249 + 250 + 251 |
| `wattpilot_batterie_kwh` | davon aus Batterie | Leistung von Batterie an Wattpilot (250) |
| `wattpilot_netz_kwh` | davon aus dem Netz | Leistung vom Netz an Wattpilot (251) |

Zusammenhänge (bis auf Rundung und Messtoleranz):

- PV-Erzeugung = `einspeisung_netz` + `batterie_gespeichert` + `direkt_verbraucht` + `wattpilot`
- `gesamtverbrauch` = `netzbezug` + `eigenverbrauch`
- `wattpilot_gesamt` = `wattpilot` + `wattpilot_batterie` + `wattpilot_netz`

Hinweis: Der Solar.web-Rohkanal „Direkt verbraucht“ (100) enthält auch den PV-Strom an den Wattpilot.
Die Energiebilanz weist diesen Anteil separat als „Energie Wattpilot“ aus. `direkt_verbraucht_kwh` und `wattpilot_kwh`
folgen dieser Darstellung.

## Berechnung

- Solar.web liefert im Tagesverlauf nur Leistungswerte im 5-Minuten-Raster. Energie (kWh) gibt es dort nur als
  Tagessummen. Das Tool berechnet die Energie deshalb aus der Leistung.
- `*_w` sind Mittelwerte der 5-Minuten-Werte im Intervall.
- `*_kwh` ist die Energie im Intervall: Summe der 5-Minuten-Leistungswerte × 5 min. Fehlende Messpunkte tragen nichts bei.
- Solar.web liefert Leistungen je nach Größenordnung in W oder kW (Feld `yAxis`). Das Tool rechnet alles einheitlich in W um.
- Negative Intervallwerte (W und kWh) setzt das Tool auf 0. Sie entstehen durch Messrauschen oder durch zeitlich nicht
  ganz synchrone Kanäle bei `direkt_verbraucht` (100 − 249).
- Die Daten treffen mit einigen Minuten bis etwa einer Stunde Verzögerung ein. Ein noch unvollständiges Intervall wird
  weggelassen (außer mit `-partial`), damit die kWh-Werte nicht zu niedrig ausfallen.

## Abgleich mit Solar.web

Tageswerte Dezember 2026:

| Tag | Netzbezug (berechnet / Solar.web) | Direkt verbraucht (berechnet / Solar.web) | Batterie gespeichert (berechnet / Solar.web) |
|---|---|---|---|
| 03.12.2026 | 64,85 / 64,85 kWh | 7,00 / 7,00 kWh | 2,85 / 2,85 kWh |
| 04.12.2026 | 33,27 / 33,13 kWh | 2,53 / 2,53 kWh | 0,29 / 0,29 kWh |

Monatssummen August 2026 (Solar.web-Energiebilanz, Ansicht Produktion):

| Wert | berechnet | Solar.web | Abweichung |
|---|---|---|---|
| Energie ins Netz eingespeist | 485,53 kWh | 485,66 kWh | −0,03 % |
| Energie in Batterie gespeichert | 297,28 kWh | 297,50 kWh | −0,07 % |
| Energie Wattpilot | 78,14 kWh | 77,48 kWh | +0,85 % |
| Direkt verbraucht | 274,65 kWh | 273,95 kWh | +0,26 % |
| Summe = PV-Erzeugung | 1134,51 kWh | 1134,59 kWh | −0,01 % |

Die Monatssummen weichen höchstens 0,9 % ab, die gesamte PV-Erzeugung praktisch gar nicht.
Die kleinen Unterschiede betreffen nur die Aufteilung zwischen Wattpilot und Direktverbrauch.

## Funktionsweise

1. Login: `GET /Account/ExternalLogin` → Fronius-Login (WSO2) → `POST https://login.fronius.com/commonauth`
   → OIDC-`form_post` zurück an `/Account/ExternalLoginCallback` (Sitzungs-Cookies im `cookiejar`).
2. Daten: `GET /Chart/GetAnalysisChart?pvSystemId=…&year=…&month=…&day=…&interval=day` (Highcharts-JSON, 5-Minuten-Werte).
3. Bei abgelaufener Sitzung erfolgt automatisch ein neuer Login.

Hinweis: Das ist eine inoffizielle Schnittstelle der Weboberfläche und kann sich ohne Ankündigung ändern.
