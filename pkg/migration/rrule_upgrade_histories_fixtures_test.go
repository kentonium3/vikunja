// Vikunja is a to-do list application to facilitate your life.
// Copyright 2018-present Vikunja and contributors. All rights reserved.
//
// This program is free software: you can redistribute it and/or modify
// it under the terms of the GNU Affero General Public License as published by
// the Free Software Foundation, either version 3 of the License, or
// (at your option) any later version.
//
// This program is distributed in the hope that it will be useful,
// but WITHOUT ANY WARRANTY; without even the implied warranty of
// MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
// GNU Affero General Public License for more details.
//
// You should have received a copy of the GNU Affero General Public License
// along with this program.  If not, see <https://www.gnu.org/licenses/>.

package migration

import (
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"xorm.io/xorm"
	"xorm.io/xorm/schemas"
)

// WP04 fixtures. Everything here is MANUFACTURED: no production data, no Office2
// snapshot. The schemas are never created by the candidate under test:
//
//   - history "U": the schema and migration table written by upstream U's own binary
//     (spec-kitty mission rrule-realign-baseline-01M8ZKAD, U = fixtureUSourceRevision)
//     on an empty database of the engine, introspected back out of that engine.
//     Legacy tasks.repeat_after/repeat_mode present, neither RRULE ID recorded.
//   - history "R7": the same U database after the published v2.8.0-rrule.7 binary
//     (fixtureR7SourceRevision) ran its own `migrate` over a seed legacy-repeat task, so the
//     schema, the task_repeat_legacy_backup table and both RRULE IDs are what rrule.7 itself
//     wrote. No legacy task columns.
//
// The introspection used the minimum-version image of each engine family (MySQL 8.0.46,
// MariaDB 10.2.44, PostgreSQL 9.5.25, SQLite from the U binary's bundled driver), so the
// statements restore on both the current and the minimum image. The rows are not part of
// the blobs: the datasets below are written by the test through plain SQL, so the expected
// logical records are explicit in this file. Raw artifacts, the generator script and the
// image digests are kept with the matrix evidence (fixtures/ next to r-check-records.tsv).
const (
	fixtureUSourceRevision  = "c5ae247b3cf3e2c3d1e5ad7d810edf35431990ad"
	fixtureR7SourceRevision = "9213eb66ace0cb7be3e5f779832d7cdbb9167d0b" // tag v2.8.0-rrule.7

	fixtureConstruction = "U binary `migrate` on an empty DB of the engine, then DDL introspection " +
		"(sqlite3 .schema / mysqldump --no-data / pg_dump -s -O -x); R7: U DB plus one seed legacy task, " +
		"v2.8.0-rrule.7 binary `migrate`, introspection again; normalised to one statement per line, gzip, base64"
)

var fixtureImageDigests = map[string]string{
	"mysql-min":   "mysql:8.0@sha256:7dcddc01f13bab2f15cde676d44d01f61fc9f99fe7785e86196dfc07d358ae2b",
	"mariadb-min": "mariadb:10.2@sha256:df0221d698d67296d78a35bc5687f0cb0df6b3cad6712e8cfafa65c006f5581c",
	"pg-min":      "postgres:9.5@sha256:75ebf479151a8fd77bf2fed46ef76ce8d518c23264734c48f2d1de42b4eb40ae",
}

type fixtureBlob struct {
	statements int
	ids        int
	rawSHA256  string // sha256 of the unnormalised introspection output
	sha256     string // sha256 of the decoded, normalised text
	gz         string
}

// Code generated from the engine introspection recorded in fixtureProvenance; DO NOT EDIT BY HAND.
var fixtureBlobs = map[string]fixtureBlob{
	"sqlite/U": {statements: 169, ids: 164, rawSHA256: "37c05b5ebe5706adbbd95ba56cf0fdccd95e86a64b111fb392bbe5fdc20d6166", sha256: "b689a4841df7d12ae5ca78a1983ae0d111badaa15d378d19a4f2ca0699b95293", gz: "" +
		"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" +
		""},
	"sqlite/R7": {statements: 169, ids: 166, rawSHA256: "9377eebe0becb9d6b836b68252ac9e0311f46a82aba5fffba76ba7fe6f87aa2c", sha256: "7df012e1cc6885cb17e4fee8b3d3baa4911dc92376d2c0237e73b17dd2fd8cfd", gz: "" +
		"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" +
		"wx9dAAA=" +
		""},
	"mysql/U": {statements: 43, ids: 164, rawSHA256: "04fc76115dec7f93309384b43f2682ec0cc914d7a056f3329bba08677847d600", sha256: "03160203dcba2be4ca6c38b15ee3dbb15e2952440aabae057d4f6702d5e481eb", gz: "" +
		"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" +
		"s7y7/+4vCXOkOkJgAAA=" +
		""},
	"mysql/R7": {statements: 44, ids: 166, rawSHA256: "ac31090afc7d7f5395f1483e260cff7e0e7dc84883eb6f8e5d81c9b96b40193c", sha256: "32f3e6ec422d7e2d13019945f84a822fe0134a3ee087325cc7a657464f0c1479", gz: "" +
		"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" +
		""},
	"mariadb/U": {statements: 43, ids: 164, rawSHA256: "f4dc80225d73a1f799c948473efb4a5296ee906f581502c813930ddce2e6df07", sha256: "77c2f0fa764c1151df9cf4a6a5fc9414086399879da514bb2f0869812ceaef04", gz: "" +
		"H4sIAAAAAAAC/9Uca4/jtvF7foW/RQfsB1EvSwUCdHPZNode7prLHtB80so2d62uLRmSvHeXX98ZvTikqIdlbdMWaHA7GpLznuGQ" +
		"9NtPd7f3d6v72x/f360eolMcFukzT/KHlbF6iHcPq038FCeFYZlvVh8+3q8+fH7/fnX7+f5j+O7D2093v9x9uL9ZPRRxceAPq5co" +
		"2+6jzLBcV2DjZ5wyzKNDoeD8dPe328/vFbx9lO+n4B2ivAh5/LQns/o9uPk+slxP4HlOB/HEs2Oc53GKzBf8a0E54F9PccbzMIK1" +
		"dlHBi/jI6fdtxgG6039MvyQ8C3uEebP656d3v9x++n31j7vfVwbK/M3N6vOHd79+vitBD59/vQuFYsp5JqBRWRpUslOGNeIyZPHB" +
		"0HLMu5/+1R1D1WF0VfRm9WZ19+Hv7z7c/fAuSdKffmzl//bn20+/3d3/cC4e/ePG+e6tZJKb8/aZF/PsUdXiKUv/zbdF+BLzL/36" +
		"eDjEx7iQPjakmjhJmscFWAnoOj1vDly1o0FTOJ92/R/rkeHm23XGUouMWMpM2T9GL2kWF7ySPk9ArAOkPZzzITN/eI4T+IYfGOtn" +
		"Saxy0054U42dzUZ84BcaUBIdNfZzjFuoovQ8/oP38d01CL3FXK33ks/rtX6INvwQFlH+fKnXwZAhtyrn7f8+5DhT2Cd0S0GyDVkU" +
		"QRBjCML6kFvGjJbHq4R7bXaV5bbj+TaLT1VMOqTJk85A9/xruE0PaUZy4Js5hjg/vk3W4RI2HG8hM/EwL6LifKG44wRGJVteUtEI" +
		"y/YkIUAtcIJCQRMjXqJDXMpArhWWShKThCgxv4Qwk2csAbJLo6hcyTmyHZEQq1ZidZrut0FRq+kpofkaCY+Tp7D4duLj2Kcoz7+k" +
		"2a4nzKMQ/lT/EKoYLAQpXlMDNtWfCHEEiUrUoPLtGyCL1ZDFPDRIyM+Q5TnXPI/xUxZV0a82zqG9gxQtexGvJWVW4Bmpn6rJ0yys" +
		"PGeISVg964QgMtVjnMT5fiRG8SyDxaqqrVnMNd/o0Y48z6OnHofecyBnA24xuN75dEijXVnFqFJQMKNtEb/wUCcvGXOKS6k6G/Sr" +
		"DrJKiqESR12hM1pl2VCFMNcnkrSIH+NtudilpW85NNp0tUCDN5m/mwNVA5XH5ueNLrxflgSkoA0Rd366nWIjkjj1xaWMUknAqCTR" +
		"j0aZNCjLc/WeRudiD4Xeji8be3BGoVFm+W8u6o4cYtjWhZ3QLBVUO5gCmD9ncdegcPkQxh0OPHkaIETGg6BU7FOyKFt2w0GEPRg0" +
		"KF4lSKMS6FwtN4aCVWoOGaHSdfPXUN00Wlnt+KnYj+/S6Vo3kuESW++Quby9N1OU27Jtek4KXktjnNWyOQXZjX8djTAy8wvSjZ2o" +
		"ZXut43yX3a++Zgw2S0CGPYX5SOurajyBHpLH+Olcp7pjafHNSjRs69D1C+/4Y3Q+FHVnayRz7NKET8Oc0o2bHR0kFetzhozS7xy9" +
		"QzRyMTTCGphAkZWhSu9KA/8TOh3xDluIjzHP5MA/pyEy0rmH3WKGia3H51TCIEHCQlAc4u4yTr6VPtFT0myi7fNTBgFtUkFMsDeH" +
		"c6YcoWiK9tdrYu/4gY91Pxqc7j5aQSxD9OmcPQ1PeIE7DntiHgqNG0L7WkyN7g2NQWjH6rRr6HSuHU1FbFCBz3VWUPZ2xk5hpGYc" +
		"PS+oEapU1JOrosOZBoRlC7iWb71RiM+EFXpCMYhcsWVIXOoH1EwaNbd6JLLDbLeWM9WdRxCCwirRX6jydpBaoS8RuceiLQTQ5kRK" +
		"CqA0br5q900SnN5mZBR9NJmrNt6cTittLqU3PeKWukN2PA6XtPUSY/87eUz19Vh8CqPdDrZ8Oc2x2pSHyg5r0sfTXhrvtvGuOlHW" +
		"L40YGApfIM9n4TP/phidLoNULZnXKfMarVx04N4O0ttQ83VJnz9vWg+80OfrAFY1ejU7hmvPhY/nYkpFdLWiqASaII2kkSBd8nij" +
		"PYMenVGvSt2iTcuc/jk6aCj3yAMWtJpyWx2BNT4lnC97GjzWcLpS2zLleuUoOLpT3n7sxaVcFNF2fwQFLytn3e7hwjsnozcYpitE" +
		"MDmkEoJFyuNre+Ll3PQ6kb5HQFPlsGinXSfSCqK5olP+geOp1d10Zu6IqBkvbd31G/7ueiM23uB22DO6dF2jim16nGHu9ahuBYpN" +
		"1sHm54g2R6/pdKvHmV7QMD7gAi3KgldPqvHY7wyjQxzlfGqjtL9HOipVLf8SDR2Q0vy6qZfviEg3y3JyahoklYwWCQTdpsuInFoa" +
		"ZocJZYYRxxfY5YSC3K7j3whmBqZ57QiS8cOcE84RbabFHvL5CFKztOZ8/PrsOqPUaUUxEFQEDmGxaVPIXN8oDF6ppiM6a7asmppZ" +
		"Z1zIrnh74XjrJU4HO5AtapEONVQv0FMti0E9NThTvFZgC4kYQjpXae6clEfr1W0FPikWDtf1Wpkoq9TAemcmLHKJMnuZe+STulkT" +
		"zlrTRN/IogdZg330Mw/xWz9Gxk/ltZvH8kxvyMxLPPmsTn9BDjwmgz3o0Gzl9aMRyniyG8GYdEIDHrzFjnslS/1hxrQz3oezfD+h" +
		"y9Y2fUELPEZPnOxR+o4wzFc/RpmUXaaetUyNYMNXHcR9aXKeWYl/UlU3dLjRQW3mK/1E+IKyUGkZN8JXNEuWtlMdffZ8bsip/6lB" +
		"IssPLEU9w6B+0s/d4HFwhSp7uSF7fRdduJ4h3HB2VOXRMTzy4+by/I4jZzeIoh0kuKHoeXVZRRjrSdYUQ9cP6sNtOTdaIVwl/pmH" +
		"7cPyX/YW9quey0hCGNBVi6JTQC/yNEeUh/Tepr5CzbOeMF11IDcpwcA4niXRIRxLnyCCc9/NoqubL3jUdILkH29HTxKmWtSAJeWh" +
		"IhpDkdVsPQNn2PHP4oUvcOqq9mkFq7a2K8qXcDpfxoSifO2UUbSD9998GEOl26NcikFZNSjjvSPGkgDFHdvbUdzF700WaXFa1L5y" +
		"DprTdGV5gjfJd0OJ+pwdtLYwSaPAx/UPnM5JfjpE+T487dMivfxKxNABSzt3PPyMompf652ibm33vpiaIimFxwWEVhlEeSK5dLRq" +
		"UoWUTpCc27f3d59WQNSqJmr19uP790hV/Xe4iRPNYwPlvuysqa4tKBWBDe6jVNzq71oqBnkYXcOmLFdihq1AjGbsTSuk60wheYkL" +
		"Xj33mlGu0OEDaWy4Zl1GRSojEzTVHVJB8I9yrMzdjbbs7Jlqwd2CusKiJeWEi0XH6GtYNRIHLmWr37X7Ce2TE7VUeY5PIT9G8aG6" +
		"Y54dJ98y+ROfeHZ0dJH5Dd9D6jW1Vytoy4Xm/KTMlFts5G2xO+23JpaJEJpfYpElS38YpdXCVTKc//sVXffKhv1YPIEe2s2VfjWM" +
		"coK9AD4JnoDaPJfVPRPBe/OdZo/WeaOXCIr09nbg8BvZGnnC7fqhjWubTnUfq9gjDmiGimGGm/I4L3vM5eNL8Ltai/qbripyLeUe" +
		"bMTEvmTTMJxKUt+4alfU1rMahXxvBn8xze/J651pG8xNWoTam8AK3hfOn6stWtds2sufydM5og8GNaaHnPxRdoCHn40fePVyd7vn" +
		"u/NhygsHRC/vnzZiC/Ny39s36DFLkwL3zzkvQB1PeY9VfS2yqMVp8rge85TCnnWCib96RhvPYlWR2zycbf+txlYIBorjGqord4fo" +
		"HcvQO9z48NrVjB4f1Eyg8QBD5xfdoaoODVWr3SGjvm6MhoPupLJbGrKbXpXZZravRwqE/6P2tSyF/rKC4Iw0mhTsSR1sdczSLewv" +
		"fLNP08t/Uyp74vgq/ND/5JW/VNcI+37ubeQR6OivSLTNraEEsYnyeBuWL72rqwsTkXXVlvs/+MtMjfr05tl+nWRqLfZVl6j/Gu9W" +
		"lskC07Ycy3Q906Mg31w7jm0KEPzByv8JkMuYZVoWMynIYYG1dgICKqd3HDJwzXzLhP+SFX0AMZPZtgAF8F/fhbEUZMHfviUGMhOG" +
		"Bo5l+wSEEzFKPdC5tkzHsdYyCP5vN3MBRciOydYuAVmA6YOEfAGyTR+JcF0ZhIuaBASkMsdxOiDPcgTIYWtYDxalIN+yQdyWCvJM" +
		"siLI1GJuYPkU5AKeZ5PpXROkYa/NgICYy9YoRhkUuK7jUZDHQKbOmoBAj7CkND2CHI8R6j0wAGZbVBKexVASLmHIB1vybdsl04OF" +
		"gQRdN6AgpMykIkRzAm24PgV5DAgl1DPTQoZ8S6wIlgorMo8wBBCfuWCrTAJZ+A+HggIG22MhaJgdTBckL9SBILBWZ80oCH0DWacg" +
		"dKDAtQXIRrpcy3IpyC+NeC1Ajgn27LqmLYFgBc+VQGBM5loC4YI2o6QiyANHo9MDCiIREAgGASah3gMiQMwmkQRYFpDKKBaAgCVX" +
		"woIVwc/o9GuwEWZ7QkMAAqW5YKs2BaHXgnfLIIY2TUGgISsQZsLAviwICyLAIAiwAmdNVmSoHDB0RwYBLoSrBlSaDjIkVgSpgwDB" +
		"noVN4Gou2rXbSgKngdlAkASEugANCVJxPR+XtVssiLOgENcKhCRsCDCgWjBzX4A8lKppO2Sgb4EmLde2KchnFkRfCrKBHdcXAcYG" +
		"HyrjpTA5AMFMpuUJi7ZL+3Ucj6zIUK42CNEmIGAzYMT5HBAhxom1wALjRR7tdRu2S1CA1upQUGk5lpAqgjC6uNJAmB6GmRYFQegD" +
		"2UhYGEtEOqlBCKNYYCZgwi6ZywFRW6DttQCVrmCRmOOUjgAcCCOHcAaytxkxcnQ9UIftOQ4FBegvrMVycXLwNNeiIAh7QIXwbRfo" +
		"skA4TAR3F0ItEGL5IvqCHyJVtieEA1LATG77wuRQCmDATiA05Fakgku2PHpAo21i3l4LkIUc2LajgDD42RIIXA3SEQXBEuCPHgV5" +
		"IFUIfgJk41ywJhnoQFYIHJ8S4bCydBB6RBCUIrZrk+ndMulLc3llILJcMheQAIbpWQEFBeAwDqMDMTxijhGgNYY+xxbJECfH3BEI" +
		"PXpYhqhEYODznEAkVgSh2hjzFRALbDI9WDxYl88Ij1BGMVOeHuQJluM7hAiMhR6YXCCDfGUgRkwFBEQB65SIwER7Cuj0AAL927ZJ" +
		"QWCokEYVkCIJSOUm64CALkZVG2D9hTGNgBgrzWstgwLbtZ0OyKWkQrniu8SRPfQfBh4uwpDHUGWyJFhZG0LMcSgIprdI5kMQOB9U" +
		"fJ4EUtiuQYyCIMOBhgI6EPO7ieYkgYBU2zEVkEVKMgS5ZeHsSyAQmGPT6YEEiOV15f7b25/vfrmFreS7++/+AzuplYPkXgAA" +
		""},
	"mariadb/R7": {statements: 44, ids: 166, rawSHA256: "544f10aa0984826a69eb7119c14587178a40d732ce6712167c1ca81eb10bac4a", sha256: "3463cf4c26065904fca462f20ce1ecfdd2566085faa12edc8ca993385f5745dc", gz: "" +
		"H4sIAAAAAAAC/9UcXY/jtvE9v8Jv0QH7IOrLUoEA3Wy2zaKXu+ayBzRPWtnm2urakiHJe3f59Z2hLHEoUR+WtU1boMHtaEjO9wyH" +
		"pO8+3d8+3i8eb398f794io5xWKQvPMmfFsbiKd48LVbxNk4KwzLfLT58fFx8+Pz+/eL28+PH8OHD3af7X+4/PN4snoq42POnxWuU" +
		"rXdRZliuK7HxM04Z5tG+aOD8dP+328/vG3i7KN+NwdtHeRHyeLsjs/oduPkuslxP4nlOC/HIs0Oc53GKzBf8a0E54F+PccbzMIK1" +
		"NlHBi/jA6fd1xgG60X9MvyQ8CzuEebP456eHX24//b74x/3vCwNl/u5m8fnDw6+f7wXo6fOv96FUjJhnBBqVpUElO2ZYJS5DFR8M" +
		"FWMefvpXewxVh9FW0bvFu8X9h78/fLj/4SFJ0p9+rOV/9/Ptp9/uH384Fc/+YeV8d6eY5Oq0fuHFNHtsavGYpf/m6yJ8jfmXbn08" +
		"7eNDXCgfK1JNnCTN4wKsBHSdnlZ73rSjXlM4HTfdH88jw9W364zlLDJiKRNl/xy9pllc8FL6PAGx9pD2dMr7zPzpJU7gG35grJsl" +
		"ucpNPeFNOXYyG/GeX2hASXTQ2M8hrqENpefxH7yL77ZB6C3mar0LPq/X+j5a8X1YRPnLpV4HQ/rcSszb/b3PccawT+hWgmQdsiiC" +
		"JMaQhHUh14wZNY9XCffa7KrKbcPzdRYfy5i0T5OtzkB3/Gu4TvdpRnLguymGOD2+jdbhHDYcryEz8TAvouJ0objjBEYlay6oqIRl" +
		"e4oQoBY4QqGgiRGv0T4WMlBrhbmSxCghKszPIczkBUuA7NIoqlZyjmpHJMQ2K7Fzmu62QVmr6Smh+RoJj5NtWHw78mHsY5TnX9Js" +
		"0xHmUQh/qn9IVfQWghSvqgGr6k+GOIJEJWpQ+XYNUMVqqGLuGyTlZ6jynGqeh3ibRWX0Oxtn395BiZadiNeSMinwDNRP5eRpFpae" +
		"08ckrJ61QhCZ6jlO4nw3EKN4lsFiZdVWLeaa7/RoB57n0bbDoXccyFmBW/Sudzru02gjqpimFBqY0bqIX3mok5eKOcalmjrr9asW" +
		"cpMUo0kcdYXW6CbLRlMIU30iSYv4OV6LxS4tfcXQaNXWAg3eZP52DmwaqDo2P6104f2yJKAEbYi409PtGBtRxKkvLlWUUgJGKYlu" +
		"NMqkQVmeqvc0OhU7KPQ2fN7YgzNKjTLLf3dRd2Qfw7YubIVmpaDawBTA/CmL2waFy4cwbr/nybaHEBUPglKxS8mibN4NBxF2b9Cg" +
		"eKUgjVKgU7VcGQpWqTlkhFLX1V99ddNgZbXhx2I3vEuna90ohktsvUXm/PZeTSG2Zev0lBT8LI1hVkVzCrIb/zoYYVTmZ6QbO1Hz" +
		"9lqH+Rbdr65mDDZLQIYdhflA66tsPIEekud4ezqnuoOw+GolGrZ16PqFN/w5Ou2Lc2drIHNs0oSPwxzTjZscHRQV63OGitLtHJ1D" +
		"NHIxNMLqmaAhK6MpvSsN/E/odMQbbCE+xzxTA/+UhshA5x52ixkmtg6faxIGCRIWguIQd5dx8k34REdJs4rWL9sMAtqogphgr/an" +
		"rHGEoina366JveF7PtT9qHDa++gGogjRx1O27Z/wAnfs98Q8lBo3pPa1mBrdGxqD0I7VadfQ6Vw7morYoAKf6qyg7PWEncJAzTh4" +
		"XnBGKFNRR66K9icaEOYt4Gq+9UYhPxNW6AlFL3LJlqFwqR9wZtI4c6tHIjvMems5Ud15BCEoLBP9hSqvBzUr9Dki91C0hQBanUgp" +
		"AZTGzTftvimC09uMiqKPJlPVxqvT6Uabq9GbHnBL3SE7Hocr2nqNsf+dPKf6eiw+htFmA1u+nOZYbcpDZYdn0ofTXhpv1vGmPFHW" +
		"L40YGApfIc9n4Qv/1jA6XQYpWzJvU+ZVWrnowL0epLeh6uucPn9a1R54oc+fA1jZ6NXsGK49Fz6cijEV0dWKohKogjSSRoK04PFG" +
		"ewY9OKNelbpFq5Y5/XNwUF/uUQfMaDViWx2BNW4Tzuc9DR5qOF2pbZVyvXIaOLpT3m7s2aVcFNF6dwAFzytn3e7hwjsngzcYxitE" +
		"MtmnEoJFyuNre+JibnqdSN8joKmyX7TjrhNpBVFd0RF/4HhqdTetmVsiqsYrW3f9hr+93oCNV7gt9ow2XdeoYp0eJpj7eVS7AsUm" +
		"a2/zc0Cbg9d02tXjRC+oGO9xgRplxqsn5Xjsd4bRPo5yPrZR2t0jHZSqln+Fhhao0fy6OS/fEpFulvnkVDVIShnNEgjaTZcBOdU0" +
		"TA4TjRkGHF9iiwkluW3Hv5HM9Ezz1hEk4/spJ5wD2kyLHeTzAaRqac35+PXZdUKpU4uiJ6hIHMJi1aZQub5pMHilmg7orNm8aqpm" +
		"nXAhu+TtleOtlzjt7UDWqEXa11C9QE9nWfTqqcIZ47USW0rEkNK5UnNHvLWx59to/U10LU/HPiUKgYkh0bM4ReoTrMBTT4eGz96u" +
		"DRmnRFwWKO9f8FHRvX+notVyY5Uz8LzXlD42x8Zhnpvxo/pzI06P00TfmqNHc70nAyce4rdujCN4bAZ74D7bEtefBubhyWYAY9QJ" +
		"EUSQNXb8S871hynjzpifTur9iDZb6/QV7eUQbTnZI3UdoZhvfowzKruNPuspA0JOo2wnUvicpYdwfcrEaUupRn1DeGxg7r/BIa+B" +
		"k2PaUqujitW+M5sWajWfcBbpEI2FhMHdSIfRLClMsjzR7fhckXP+pwaJLN+zFHU4g7pfN3e9p9wlqnRRQ7prO1aqMe4Ha2zw5NEh" +
		"PPDD6vLCBEdO7mxFG8jMfUHy6nqQMNZRZVAMXSOrC7fm3KiFMDl34fiJtwT65T/v9fE3PVBShNCjqxpFp4BO5HGupg7pvAZ+hZon" +
		"vb266iRxVGaCcTxLon04lHdBBKeuK1FXd43wjOwIVUO8HjwCGWtRPZaUhw3RGA1ZTdYzcIZHFVk8881TXXE+ri7VFoWFeMKn82XM" +
		"MI2vrfqLth7/my96qHQ7lEsxKKsGZbxzxFASoLhDm1KKO/uFzyItjrPaV85Bc5p2Mk/wCvymL1Gfsr3WFkZpFPi4/mXWKcmP+yjf" +
		"hcddWqSX3+XoOxmq547733+UfXe9U5x78p1PvcZIqsHjDEIrDUIcpc4drapUoaQTJOf27vH+0wKIWpyJWtx9fP8eqTr/Ha7iRPNK" +
		"onHRd9JU1xaUDYH17pSauOXfZ6kY5EX3GTZmOYEZ1gIxqrE3tZCuM4XkNS54+U5tQrlCh/eksf6adR4VNRkZoan2kBKCf4ixKnc3" +
		"2rKzY6oZdwvNFWYtKUfciDpEX8OyX9hzm7z5Xbuf0L6VaZYqL/Ex5Ico3peX47PD6Osxf+Lb1JaOLjK//gtUnab2ZgWtWGjKb+GM" +
		"uX5HHkW7434kY54IofkJGVWy9Bddai1cJcPpP7zRdq+s34/l2+2+3Zzwq36UI+wF8C3zCNTqna/ufQte+G81e7TOG71GUKTX1xr7" +
		"H/eekUc8C+jbuNbpVPexjD3yZKmvGGa4KY9z0ZwWr0bB785a1F/RbSKfpdyBjZjYeSxbguNJ6hpX7orqelajkO/N4C+m+T15djRu" +
		"g7lKi1B7hbmB94Xzl3KL1jab+tZqsj1F9KWjxvSQkz9Ej7f/vfuel0+O1zu+Oe3HPM1AdHFxthJbmIt9b9eg5yxNCtw/57wAdWzz" +
		"Dqv6WmRRjVPlcT3mMYU96wgTf/OMNpzFyiK3evFb/7sZWyEYNBzXaLpye4jesQy9ww0PP7ua0eGDmgk0HmDo/KI9tKlDo6nV9pBB" +
		"XzcGw0F7UtUtDdVNr8psE9vXAwXC/1H7WpVCd1lBcAYaTQ3sUR3s5pi5W9hf+GqXppf/GFa25ficfd/9Vpe/lvcfu36nbuD16uDP" +
		"X9TNrb4EsYryeB2KJ+rlDYWRyLpqy/0f/EmpSn1686y/jjK1Gvuq299/jTcLy2SBaVuOZbqe6VGQby4dxzYlCP5g4n8S5DJmmZbF" +
		"TApyWGAtnYCAxPSOQwYumW+Z8F+yog8gZjLblqAA/uu7MJaCLPjbt+RAZsLQwLFsn4BwIkapBzqXluk41lIFwf/tai6gCNkx2dIl" +
		"IAswfZCQL0G26SMRrquCcFGTgIBU5jhOC+RZjgQ5bAnrwaIU5Fs2iNtqgjyTrAgytZgbWD4FuYDn2WR61wRp2EszICDmsiWKUQUF" +
		"rut4FOQxkKmzJCDQIyypTI8gx2OEeg8MgNkWlYRnMZSESxjywZZ823bJ9GBhIEHXDSgIKTOpCNGcQBuuT0EeA0IJ9cy0kCHfkiuC" +
		"pcKKzCMMAcRnLtgqU0AW/sOhoIDB9lgKGmYH0wXJS3UgCKzVWTIKQt9A1ikIHShwbQmykS7XslwK8oURLyXIMcGeXde0FRCs4LkK" +
		"CIzJXCogXNBmlFQEeeBodHpAQSQCAsEgwCTUe0AEiNkkkgDLAlIZxQIQsOQqWLAi+Bmdfgk2wmxPaghAoDQXbNWmIPRa8G4VxNCm" +
		"KQg0ZAXSTBjYlwVhQQYYBAFW4CzJigyVA4buqCDAhXBVgYTpIENyRZA6CBDsWdoEruaiXbu1JHAamA0ESUCoC9CQJBXX83FZu8aC" +
		"OAsKca1ASsKGAAOqBTP3JchDqZq2Qwb6FmjScm2bgnxmQfSlIBvYcX0ZYGzwIREvpckBCGYyLU9atC3s13E8siJDudogRJuAgM2A" +
		"EedzQIQYJ5YSC4wXebSXddgWoACt1aEgYTmWlCqCMLq4ykCYHoaZFgVB6APZKFgYS2Q6OYMQRrHATMCEXTKXA6K2QNtLCRKuYJGY" +
		"4whHAA6kkUM4A9nbjBg5uh6ow/Ych4IC9BdWY7k4OXiaa1EQhD2gQvq2C3RZIBwmg7sLoRYIsXwZfcEPkSrbk8IBKWAmt31pcigF" +
		"MGAnkBpyS1LBJWsePaDRNjFvLyXIQg5s22mAMPjZCghcDdIRBcES4I8eBXkgVQh+EmTjXLAmGehAVggcnxLhMFE6SD0iCEoR27XJ" +
		"9K5I+spcnghElkvmAhLAMD0roKAAHMZhdCCGR8wxErTE0OfYMhni5Jg7AqlHD8uQJhEY+DwnkIkVQag2xvwGiAU2mR4sHqzLZ4RH" +
		"KKOYqU4P8gTL8R1CBMZCD0wuUEF+YyBGzAYIiALWKRGBifYU0OkBBPq3bZOCwFAhjTZADUlAKjdZCwR0MaraAOsvjGkExJgwr6UK" +
		"CmzXdlogl5IK5YrvEkf20H8YeLgMQx5DlamSYKI2hJjjUBBMb5HMhyCstBoDEcRUELgo1IWeAmKtgQhSBkIeBD0GdCBWASYanQIC" +
		"hmzHbIAsUrghyBXlta+AQKyOTacHEiDin+v73+5+vv/lFjacD4/f/Qfgej5Dw18AAA==" +
		""},
	"postgres/U": {statements: 309, ids: 164, rawSHA256: "e275353b253e85c298001793667bb35ec3b7f55f52e8f99a43d46b7ed8be817b", sha256: "3d6947cc528dfca20ecfa5158cd6402a0388f9346cc1ef1ef9cd0bf988265b15", gz: "" +
		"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" +
		""},
	"postgres/R7": {statements: 310, ids: 166, rawSHA256: "e46c384311382789cf11c14d3866f04184b563d75bb741c440403f53f1631c99", sha256: "3044345074af6dea0cb37551a1a4b2d67b7dbba77d367eaf8d8cbd1757611891", gz: "" +
		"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" +
		"AkT8YX3/6c2vl+8v8qvrq5uf/hfRjirTY5kAAA==" +
		""},
}

type historyKind string

const (
	historyFresh    historyKind = "fresh"
	historyU        historyKind = "populated_U"
	historyRRule7   historyKind = "populated_rrule7"
	rruleIDFirst                = "20261022220000"
	rruleIDFilters              = "20261022220100"
	laterUpstreamID             = "20261112082349"
)

// fixtureFamily names the blob family of the connected engine. MariaDB speaks the mysql
// dialect, so it is told apart by its version string.
func fixtureFamily(t *testing.T, x *xorm.Engine) string {
	t.Helper()
	switch x.Dialect().URI().DBType {
	case schemas.SQLITE:
		return "sqlite"
	case schemas.POSTGRES:
		return "postgres"
	case schemas.MYSQL:
		if strings.Contains(strings.ToLower(engineVersion(t, x)), "mariadb") {
			return "mariadb"
		}
		return "mysql"
	}
	t.Fatalf("unsupported engine %s", x.Dialect().URI().DBType)
	return ""
}

// engineVersion asks the application connection itself for the server (or library) version.
func engineVersion(t *testing.T, x *xorm.Engine) string {
	t.Helper()
	query := "SELECT VERSION()"
	if x.Dialect().URI().DBType == schemas.SQLITE {
		query = "SELECT sqlite_version()"
	}
	rows, err := x.QueryString(query)
	require.NoError(t, err)
	require.Len(t, rows, 1)
	for _, v := range rows[0] {
		return v
	}
	t.Fatal("empty version result")
	return ""
}

// decodeFixture returns the statements and migration IDs of one blob and verifies its digest.
func decodeFixture(t *testing.T, family string, history historyKind) (statements, ids []string, blob fixtureBlob) {
	t.Helper()
	key := family + "/U"
	if history == historyRRule7 {
		key = family + "/R7"
	}
	blob, ok := fixtureBlobs[key]
	require.True(t, ok, "no fixture %s", key)
	raw, err := base64.StdEncoding.DecodeString(blob.gz)
	require.NoError(t, err)
	zr, err := gzip.NewReader(bytes.NewReader(raw))
	require.NoError(t, err)
	text, err := io.ReadAll(zr)
	require.NoError(t, err)
	sum := sha256.Sum256(text)
	require.Equal(t, blob.sha256, hex.EncodeToString(sum[:]), "fixture %s was altered", key)
	for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
		if id, ok := strings.CutPrefix(line, "@id "); ok {
			ids = append(ids, id)
			continue
		}
		statements = append(statements, line)
	}
	require.Len(t, statements, blob.statements)
	require.Len(t, ids, blob.ids)
	return statements, ids, blob
}

// dropEverything empties the test database without relying on the schema it holds.
func dropEverything(t *testing.T, x *xorm.Engine) {
	t.Helper()
	switch x.Dialect().URI().DBType {
	case schemas.POSTGRES:
		_, err := x.Exec("DROP SCHEMA public CASCADE")
		require.NoError(t, err)
		_, err = x.Exec("CREATE SCHEMA public")
		require.NoError(t, err)
		return
	case schemas.SQLITE:
		rows, err := x.QueryString("SELECT name FROM sqlite_master WHERE type = 'table' AND name NOT LIKE 'sqlite_%'")
		require.NoError(t, err)
		for _, r := range rows {
			_, err := x.Exec("DROP TABLE IF EXISTS `" + r["name"] + "`")
			require.NoError(t, err)
		}
	default:
		rows, err := x.QueryString("SELECT table_name AS name FROM information_schema.tables WHERE table_schema = DATABASE()")
		require.NoError(t, err)
		for _, r := range rows {
			name := r["name"]
			if name == "" {
				name = r["NAME"]
			}
			if name == "" {
				name = r["TABLE_NAME"]
			}
			require.NotEmpty(t, name)
			_, err := x.Exec("DROP TABLE IF EXISTS `" + name + "`")
			require.NoError(t, err)
		}
	}
}

// restoreHistory independently restores one manufactured history: it empties the database,
// replays the blob's DDL and records the blob's migration IDs. Fresh is the empty database.
func restoreHistory(t *testing.T, x *xorm.Engine, history historyKind) (ids []string, blob fixtureBlob) {
	t.Helper()
	dropEverything(t, x)
	if history == historyFresh {
		return nil, fixtureBlob{}
	}
	statements, ids, blob := decodeFixture(t, fixtureFamily(t, x), history)
	for i, s := range statements {
		_, err := x.Exec(s)
		require.NoError(t, err, "fixture statement %d: %.120s", i, s)
	}
	for _, id := range ids {
		_, err := x.Exec("INSERT INTO migration (id, description) VALUES (?, ?)", id, "")
		require.NoError(t, err)
	}
	return ids, blob
}

// ---- datasets ---------------------------------------------------------------------------

// ownerSeed is a user (with a stored zone, possibly NULL) and the project it owns.
type ownerSeed struct {
	UserID    int64
	ProjectID int64
	Username  string
	Zone      *string
}

func zoneptr(s string) *string { return &s }

// Owners are shared by every history. Project 1 is owned by the application user the
// filters belong to and reads; its zone is UTC, like the server zone.
var datasetOwners = []ownerSeed{
	{1, 1, "wp04-owner-utc", zoneptr("UTC")},
	{2, 2, "wp04-owner-newyork", zoneptr("America/New_York")},
	{3, 3, "wp04-owner-nozone", nil},
	{4, 4, "wp04-owner-berlin", zoneptr("Europe/Berlin")},
}

const datasetReaderUser = int64(1)

// taskSeed is one task row of a dataset with its expected outcome.
type taskSeed struct {
	ID          int64
	Title       string
	ProjectID   int64
	Priority    int64
	Done        bool
	Deleted     bool
	Due         string // RFC 3339, empty for none
	RepeatAfter int64  // U only
	RepeatMode  int    // U only
	// Expected state after the history's first startup. For R7 these are the stored values.
	Rule        string
	FromCurrent bool
	// FlagNull stores NULL in repeats_from_current_date (R7 only): the historical schema permits it.
	FlagNull bool
}

func (s taskSeed) due(t *testing.T) time.Time {
	t.Helper()
	if s.Due == "" {
		return time.Time{}
	}
	d, err := time.Parse(time.RFC3339, s.Due)
	require.NoError(t, err)
	return d
}

// backupSeed is a task_repeat_legacy_backup row (R7 history only).
type backupSeed struct {
	ID          int64
	RepeatAfter int64
	RepeatMode  int
}

// recordSeed is a saved filter, a project view filter or a project view's bucket
// configuration. Before is the stored text; After the text expected after the history's
// first startup. A recorded history expects After == Before.
type recordSeed struct {
	Surface string // "saved_filters.filters", "project_views.filter" or "project_views.bucket_configuration"
	ID      int64
	Before  string
	After   string
	// Translated is the number of filter terms translated, SortsTranslated the sort_by
	// entries mapped to repeats and Unsupported the preserved terms and sort entries.
	Translated      int
	SortsTranslated int
	Unsupported     int
	// FilterStrings is the number of filter strings with at least one translated term: the
	// "filters translated" unit of the migration summary.
	FilterStrings int
	// Warnings are the exact warning texts (after "Repeat filter migration: ") a conversion run owes.
	Warnings []string
	// Want returns the task IDs the application read must return when the record is
	// expected to be usable. nil: observe the outcome only. Kanban buckets use WantBuckets.
	Want        func(ds *dataset) []int64
	WantBuckets map[string]func(ds *dataset) []int64
	// ViewID/ViewKind/Mode describe a project view row.
	ViewKind int
	Mode     int
	// Disposition overrides the derived disposition label of the record in the read evidence.
	Disposition string
	// Bulk marks a repeated page-filling record that is read only once.
	Bulk bool
}

type dataset struct {
	history historyKind
	tasks   []taskSeed
	backups []backupSeed
	records []recordSeed
}

func (ds *dataset) eligible() []taskSeed {
	var out []taskSeed
	for _, tk := range ds.tasks {
		if tk.RepeatAfter > 0 || tk.RepeatMode > 0 {
			out = append(out, tk)
		}
	}
	return out
}

// project1 returns the readable (project 1, not soft-deleted) tasks matching pred.
func (ds *dataset) project1(pred func(taskSeed) bool) []int64 {
	var out []int64
	for _, tk := range ds.tasks {
		if tk.ProjectID == 1 && !tk.Deleted && pred(tk) {
			out = append(out, tk.ID)
		}
	}
	return out
}

func wantRepeating(ds *dataset) []int64 {
	return ds.project1(func(tk taskSeed) bool { return tk.Rule != "" })
}

func wantNotRepeating(ds *dataset) []int64 {
	return ds.project1(func(tk taskSeed) bool { return tk.Rule == "" })
}

func wantAllOfProject(ds *dataset) []int64 {
	return ds.project1(func(taskSeed) bool { return true })
}

func wantOpenRepeating(ds *dataset) []int64 {
	return ds.project1(func(tk taskSeed) bool { return tk.Rule != "" && !tk.Done })
}

func wantOpen(ds *dataset) []int64 {
	return ds.project1(func(tk taskSeed) bool { return !tk.Done })
}

func wantDone(ds *dataset) []int64 {
	return ds.project1(func(tk taskSeed) bool { return tk.Done })
}

func wantNotRepeatingOrUrgent(ds *dataset) []int64 {
	return ds.project1(func(tk taskSeed) bool { return tk.Rule == "" || tk.Priority > 2 })
}

const bulkRows = 505

// bulkSavedFilterID is the first of bulkRows page-filling saved filters.
const bulkSavedFilterID = 100

// legacyCase is the shape of testdata/legacy_repeat_cases.json, reused as an independent oracle.
var wp04ProjectByZone = map[string]int64{"": 1, "UTC": 1, "America/New_York": 2, "Europe/Berlin": 4}

// buildUDataset is the populated-U dataset. cases are the shared legacy conversion cases.
func buildUDataset(cases []legacyRepeatCase20261022220000) *dataset {
	ds := &dataset{history: historyU}
	id := int64(1)
	add := func(tk taskSeed) {
		tk.ID = id
		id++
		if tk.ProjectID == 0 {
			tk.ProjectID = 1
		}
		ds.tasks = append(ds.tasks, tk)
	}
	for _, c := range cases {
		due := ""
		if c.DueDate != nil {
			due = *c.DueDate
		}
		add(taskSeed{
			Title: c.Name, ProjectID: wp04ProjectByZone[c.Timezone], Due: due,
			RepeatAfter: c.RepeatAfter, RepeatMode: c.RepeatMode, Rule: c.WantRule, FromCurrent: c.WantFromCurrentDate,
		})
	}
	// Named interval/mode coverage on top of the shared cases.
	add(taskSeed{Title: "daily interval 3", RepeatAfter: 259200, Rule: "FREQ=DAILY;INTERVAL=3"})
	add(taskSeed{Title: "weekly interval 2 from current", RepeatAfter: 1209600, RepeatMode: 2, Rule: "FREQ=WEEKLY;INTERVAL=2", FromCurrent: true})
	add(taskSeed{Title: "monthly zero interval", RepeatMode: 1, Due: "2026-01-15T12:00:00Z", Rule: "FREQ=MONTHLY;INTERVAL=1"})
	add(taskSeed{
		Title: "month-end in a NULL-zone owner project falls back to the server zone", ProjectID: 3, RepeatMode: 1,
		Due: "2026-02-01T01:00:00Z", Rule: "FREQ=MONTHLY;INTERVAL=1",
	})
	add(taskSeed{
		Title: "owner-zone month-end 2031", ProjectID: 2, RepeatMode: 1, Due: "2031-02-01T01:00:00Z",
		Rule: "FREQ=MONTHLY;INTERVAL=1;BYMONTHDAY=28,29,30,31;BYSETPOS=-1",
	})
	add(taskSeed{Title: "month-end 2032 leap", RepeatMode: 1, Due: "2032-01-31T12:00:00Z", Rule: "FREQ=MONTHLY;INTERVAL=1;BYMONTHDAY=28,29,30,31;BYSETPOS=-1"})
	add(taskSeed{Title: "deleted weekly", RepeatAfter: 604800, Deleted: true, Rule: "FREQ=WEEKLY;INTERVAL=1"})
	add(taskSeed{Title: "done daily", RepeatAfter: 86400, Done: true, Rule: "FREQ=DAILY;INTERVAL=1"})
	// Nonrecurring rows.
	add(taskSeed{Title: "plain", Priority: 3})
	add(taskSeed{Title: "plain urgent in another project", ProjectID: 2, Priority: 4})
	add(taskSeed{Title: "plain done", Done: true})
	// Page filler: more eligible rows than one page (500), so the first page is identifiable.
	id = 1001
	for i := range bulkRows {
		add(taskSeed{Title: "bulk daily", RepeatAfter: 86400, Rule: "FREQ=DAILY;INTERVAL=1", Done: i%10 == 0})
	}

	ds.records = []recordSeed{
		{
			Surface: "saved_filters.filters", ID: 1,
			Before: `{"filter":"done = false && repeat_after > 0","filter_include_nulls":false,"s":""}`,
			After:  `{"filter":"done = false && repeats != ''","filter_include_nulls":false,"s":""}`, Translated: 1, FilterStrings: 1, Want: wantOpenRepeating,
		},
		{
			Surface: "saved_filters.filters", ID: 2,
			Before: `{"filter":"(repeat_after = 0 || priority > 2)","order_by":["asc","desc","asc"],"s":"","sort_by":["due_date","repeat_after","id"]}`,
			After:  `{"filter":"(repeats = '' || priority > 2)","order_by":["asc","desc","asc"],"s":"","sort_by":["due_date","repeats","id"]}`, Translated: 1, SortsTranslated: 1, FilterStrings: 1,
			Want: wantNotRepeatingOrUrgent,
		},
		{
			Surface: "saved_filters.filters", ID: 3, Before: `{"filter":"repeat_after > 86400"}`, After: `{"filter":"repeat_after > 86400"}`, Unsupported: 1,
			Warnings: []string{"saved filter 3: left repeat_after > 86400 untranslated"},
		},
		{
			Surface: "saved_filters.filters", ID: 4, Before: `{"filter":"repeat_mode = 1"}`, After: `{"filter":"repeat_mode = 1"}`, Unsupported: 1,
			Warnings: []string{"saved filter 4: left repeat_mode = 1 untranslated"},
		},
		{
			Surface: "saved_filters.filters", ID: 5, Before: `{"filter":"repeat_after > 0 && repeat_mode = 1"}`, After: `{"filter":"repeats != '' && repeat_mode = 1"}`,
			Translated: 1, Unsupported: 1, FilterStrings: 1, Warnings: []string{"saved filter 5: left repeat_mode = 1 untranslated"},
		},
		{
			Surface: "saved_filters.filters", ID: 6, Before: `{"filter":"priority >= 3","order_by":["asc"],"sort_by":["repeat_mode"]}`,
			After: `{"filter":"priority >= 3","order_by":["asc"],"sort_by":["repeat_mode"]}`, Unsupported: 1,
			Warnings: []string{"saved filter 6: left sort_by repeat_mode untranslated, it has no equivalent"},
		},
		{
			Surface: "saved_filters.filters", ID: 7, Before: `{"filter":"0 < repeat_after"}`, After: `{"filter":"repeats != ''"}`, Translated: 1, FilterStrings: 1, Want: wantRepeating,
		},
		{
			Surface: "saved_filters.filters", ID: 8, Before: `{"filter":"repeat_after != 0 || repeat_after = 0"}`, After: `{"filter":"repeats != '' || repeats = ''"}`, Translated: 2, FilterStrings: 1,
			Want: wantAllOfProject,
		},
		{Surface: "saved_filters.filters", ID: 9, Before: `{"filter":"done = true"}`, After: `{"filter":"done = true"}`, Want: wantDone},
		{
			Surface: "saved_filters.filters", ID: 10, Before: `{"filter":"title like '%repeat_after > 0%'"}`, After: `{"filter":"title like '%repeat_after > 0%'"}`,
			Disposition: "no_legacy_term",
		},
		{
			// Two unsupported terms in one record: 2 terms, 1 affected record.
			Surface: "saved_filters.filters", ID: 11, Before: `{"filter":"repeat_after > 86400 || repeat_mode = 2"}`, After: `{"filter":"repeat_after > 86400 || repeat_mode = 2"}`, Unsupported: 2,
			Warnings: []string{"saved filter 11: left repeat_after > 86400 untranslated", "saved filter 11: left repeat_mode = 2 untranslated"},
		},
	}
	for i := range bulkRows {
		ds.records = append(ds.records, recordSeed{
			Surface: "saved_filters.filters", ID: bulkSavedFilterID + int64(i), Before: `{"filter":"repeat_after > 0"}`, After: `{"filter":"repeats != ''"}`,
			Translated: 1, FilterStrings: 1, Want: wantRepeating, Bulk: true,
		})
	}
	ds.records = append(ds.records, viewRecords(historyU)...)
	return ds
}

// viewRecords are the project view and bucket-configuration records. U carries the legacy
// text; rrule.7 carries what its conversion left, including surviving legacy references.
func viewRecords(h historyKind) []recordSeed {
	if h == historyU {
		return []recordSeed{
			{
				Surface: "project_views.filter", ID: 1, ViewKind: 0, Before: `{"filter":"repeat_after != 0"}`, After: `{"filter":"repeats != ''"}`,
				Translated: 1, FilterStrings: 1, Want: wantRepeating,
			},
			{
				Surface: "project_views.filter", ID: 2, ViewKind: 0, Before: `{"filter":"repeat_after > 1"}`, After: `{"filter":"repeat_after > 1"}`, Unsupported: 1,
				Warnings: []string{"project view 2: left repeat_after > 1 untranslated"},
			},
			{
				Surface: "project_views.filter", ID: 3, ViewKind: 0, Before: `{"filter":"repeat_mode = 2"}`, After: `{"filter":"repeat_mode = 2"}`, Unsupported: 1,
				Warnings: []string{"project view 3: left repeat_mode = 2 untranslated"},
			},
			{
				Surface: "project_views.bucket_configuration", ID: 4, ViewKind: 3, Mode: 2,
				Before:     `[{"filter":{"filter":"repeat_after > 0","order_by":["asc"],"sort_by":["repeat_after"]},"title":"Repeating"},{"filter":{"filter":"done = true"},"title":"Done"}]`,
				After:      `[{"filter":{"filter":"repeats != ''","order_by":["asc"],"sort_by":["repeats"]},"title":"Repeating"},{"filter":{"filter":"done = true"},"title":"Done"}]`,
				Translated: 1, SortsTranslated: 1, FilterStrings: 1,
				WantBuckets: map[string]func(ds *dataset) []int64{"Repeating": wantRepeating, "Done": wantDone},
			},
			{
				Surface: "project_views.bucket_configuration", ID: 5, ViewKind: 3, Mode: 2,
				Before:     `[{"filter":{"filter":"repeat_mode = 1"},"title":"Monthly"},{"filter":"repeat_after = 0","title":"Old string format"}]`,
				After:      `[{"filter":{"filter":"repeat_mode = 1"},"title":"Monthly"},{"filter":"repeats = ''","title":"Old string format"}]`,
				Translated: 1, Unsupported: 1, FilterStrings: 1,
				// The bare-string bucket filter is the pre-20241119 format: the application cannot read it
				// at all, translated or not, so this record is observed, not asserted.
				Warnings: []string{"project view 5 bucket 0: left repeat_mode = 1 untranslated"},
			},
			{
				Surface: "project_views.bucket_configuration", ID: 6, ViewKind: 3, Mode: 2,
				Before: `[{"filter":{"filter":"done = false","order_by":["asc"],"sort_by":["repeat_mode"]},"title":"Sorted"}]`,
				After:  `[{"filter":{"filter":"done = false","order_by":["asc"],"sort_by":["repeat_mode"]},"title":"Sorted"}]`, Unsupported: 1,
				Warnings: []string{"project view 6 bucket 0: left sort_by repeat_mode untranslated, it has no equivalent"},
			},
			{Surface: "project_views.filter", ID: 7, ViewKind: 0, Before: `{"filter":"priority > 2"}`, After: `{"filter":"priority > 2"}`},
			{
				// A top-level view filter with a repeat_after sort: translated to repeats.
				Surface: "project_views.filter", ID: 8, ViewKind: 0, Before: `{"filter":"done = false","order_by":["asc"],"sort_by":["repeat_after"]}`,
				After: `{"filter":"done = false","order_by":["asc"],"sort_by":["repeats"]}`, SortsTranslated: 1, Want: wantOpen,
			},
			{
				// A top-level view filter with a repeat_mode sort: preserved with a warning.
				Surface: "project_views.filter", ID: 9, ViewKind: 0, Before: `{"filter":"priority >= 3","order_by":["asc"],"sort_by":["repeat_mode"]}`,
				After: `{"filter":"priority >= 3","order_by":["asc"],"sort_by":["repeat_mode"]}`, Unsupported: 1,
				Warnings: []string{"project view 9: left sort_by repeat_mode untranslated, it has no equivalent"},
			},
			{
				// A top-level view filter mixing a supported and an unsupported term.
				Surface: "project_views.filter", ID: 10, ViewKind: 0, Before: `{"filter":"repeat_after > 0 && repeat_mode = 1"}`,
				After: `{"filter":"repeats != '' && repeat_mode = 1"}`, Translated: 1, Unsupported: 1, FilterStrings: 1,
				Warnings: []string{"project view 10: left repeat_mode = 1 untranslated"},
			},
		}
	}
	// rrule.7: the recorded conversion already ran, so nothing here may change. Records 3 and 6
	// are references the old conversion left behind or a client wrote afterwards.
	return []recordSeed{
		{Surface: "project_views.filter", ID: 1, ViewKind: 0, Before: `{"filter":"repeats = ''"}`, After: `{"filter":"repeats = ''"}`, Want: wantNotRepeating},
		{Surface: "project_views.filter", ID: 2, ViewKind: 0, Before: `{"filter":"repeat_after > 1"}`, After: `{"filter":"repeat_after > 1"}`},
		{
			Surface: "project_views.bucket_configuration", ID: 3, ViewKind: 3, Mode: 2,
			Before: `[{"filter":{"filter":"repeats != ''"},"title":"Repeating"},{"filter":{"filter":"repeat_mode = 1"},"title":"Monthly"}]`,
			After:  `[{"filter":{"filter":"repeats != ''"},"title":"Repeating"},{"filter":{"filter":"repeat_mode = 1"},"title":"Monthly"}]`,
		},
		{
			Surface: "project_views.bucket_configuration", ID: 5, ViewKind: 3, Mode: 2,
			Before:      `[{"filter":{"filter":"repeats != ''"},"title":"Repeating"},{"filter":{"filter":"done = true"},"title":"Done"}]`,
			After:       `[{"filter":{"filter":"repeats != ''"},"title":"Repeating"},{"filter":{"filter":"done = true"},"title":"Done"}]`,
			WantBuckets: map[string]func(ds *dataset) []int64{"Repeating": wantRepeating, "Done": wantDone},
		},
		{
			Surface: "project_views.bucket_configuration", ID: 4, ViewKind: 3, Mode: 2,
			Before: `[{"filter":{"filter":"repeat_after > 0"},"title":"Surviving legacy term"}]`,
			After:  `[{"filter":{"filter":"repeat_after > 0"},"title":"Surviving legacy term"}]`,
		},
	}
}

// buildR7Dataset is the populated rrule.7 dataset: raw stored rules, flags, backups, and
// filter text exactly as a recorded history holds it.
func buildR7Dataset() *dataset {
	ds := &dataset{history: historyRRule7}
	id := int64(1)
	add := func(tk taskSeed) {
		tk.ID = id
		id++
		if tk.ProjectID == 0 {
			tk.ProjectID = 1
		}
		ds.tasks = append(ds.tasks, tk)
	}
	add(taskSeed{Title: "daily interval 3", Rule: "FREQ=DAILY;INTERVAL=3"})
	add(taskSeed{Title: "weekly selector", Rule: "FREQ=WEEKLY;INTERVAL=2;BYDAY=MO,WE"})
	add(taskSeed{Title: "month-end", Rule: "FREQ=MONTHLY;INTERVAL=1;BYMONTHDAY=28,29,30,31;BYSETPOS=-1", Due: "2031-01-31T12:00:00Z"})
	add(taskSeed{Title: "count from current", Rule: "FREQ=DAILY;INTERVAL=1;COUNT=5", FromCurrent: true})
	add(taskSeed{Title: "until", Rule: "FREQ=WEEKLY;INTERVAL=1;UNTIL=20271231T235959Z"})
	add(taskSeed{Title: "last friday", Rule: "FREQ=MONTHLY;INTERVAL=1;BYDAY=FR;BYSETPOS=-1", ProjectID: 2})
	add(taskSeed{Title: "deleted count", Rule: "FREQ=DAILY;INTERVAL=2;COUNT=3", Deleted: true})
	add(taskSeed{Title: "plain"})
	add(taskSeed{Title: "plain urgent", Priority: 4, FlagNull: true})
	add(taskSeed{Title: "done monthly", Rule: "FREQ=MONTHLY;INTERVAL=1", Done: true, FromCurrent: true})
	ds.backups = []backupSeed{{1, 259200, 0}, {2, 1209600, 0}, {3, 0, 1}, {4, 86400, 2}, {7, 172800, 0}, {9999, 3600, 0}}
	ds.records = []recordSeed{
		{Surface: "saved_filters.filters", ID: 1, Before: `{"filter":"done = false && repeats != ''","s":""}`, After: `{"filter":"done = false && repeats != ''","s":""}`, Want: wantOpenRepeating},
		{Surface: "saved_filters.filters", ID: 2, Before: `{"filter":"repeat_after > 86400"}`, After: `{"filter":"repeat_after > 86400"}`},
		{Surface: "saved_filters.filters", ID: 3, Before: `{"filter":"repeat_mode = 1"}`, After: `{"filter":"repeat_mode = 1"}`},
		{
			Surface: "saved_filters.filters", ID: 4, Before: `{"filter":"priority >= 3","order_by":["asc"],"sort_by":["repeat_mode"]}`,
			After: `{"filter":"priority >= 3","order_by":["asc"],"sort_by":["repeat_mode"]}`,
		},
		// Surviving supported-form references: a replay would translate them. They must stay as written.
		{Surface: "saved_filters.filters", ID: 5, Before: `{"filter":"repeat_after > 0"}`, After: `{"filter":"repeat_after > 0"}`},
		{Surface: "saved_filters.filters", ID: 6, Before: `{"filter":"repeat_after = 0 && repeat_mode = 1"}`, After: `{"filter":"repeat_after = 0 && repeat_mode = 1"}`},
		{
			Surface: "saved_filters.filters", ID: 7, Before: `{"filter":"done = false","order_by":["desc"],"sort_by":["repeats"]}`,
			After: `{"filter":"done = false","order_by":["desc"],"sort_by":["repeats"]}`, Want: func(ds *dataset) []int64 { return ds.project1(func(tk taskSeed) bool { return !tk.Done }) },
		},
	}
	ds.records = append(ds.records, viewRecords(historyRRule7)...)
	return ds
}

// engineRegexp is a convenience for the version gate.
func versionGate(t *testing.T, version string) {
	t.Helper()
	if want := getenvWP04("WP04_EXPECT_VERSION"); want != "" {
		require.Regexp(t, want, version, "the engine reports the wrong version for this profile")
	}
}
