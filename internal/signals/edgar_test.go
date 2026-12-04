package signals

import (
	"testing"
	"time"
)

// Real shapes from EDGAR's current-filings feed (2026-12-03): a material 8-K, a
// routine one that must be dropped, an amendment that must be dropped, and a
// 10-Q that must not be treated as an 8-K at all.
const edgarFixture = `<?xml version="1.0" encoding="ISO-8859-1" ?>
<feed xmlns="http://www.w3.org/2005/Atom">
<title>Latest Filings - Thu, 04 Dec 2026</title>
<entry>
<title>8-K - CINTAS CORP (0000723254) (Filer)</title>
<link rel="alternate" type="text/html" href="https://www.sec.gov/Archives/edgar/data/723254/000095010326018828/0000950103-26-018828-index.htm"/>
<summary type="html">
 &lt;b&gt;Filed:&lt;/b&gt; 2026-12-03 &lt;b&gt;AccNo:&lt;/b&gt; 0000950103-26-018828 &lt;b&gt;Size:&lt;/b&gt; 273 KB
&lt;br&gt;Item 8.01: Other Events
&lt;br&gt;Item 9.01: Financial Statements and Exhibits
</summary>
<updated>2026-12-03T17:28:47-05:00</updated>
<category scheme="https://www.sec.gov/" label="form type" term="8-K"/>
<id>urn:tag:sec.gov,2008:accession-number=0000950103-26-018828</id>
</entry>
<entry>
<title>8-K - NVDA HOLDINGS INC (0001045810) (Filer)</title>
<link rel="alternate" type="text/html" href="https://www.sec.gov/Archives/edgar/data/1045810/000104581026000001/x.htm"/>
<summary type="html">&lt;b&gt;Filed:&lt;/b&gt; 2026-12-03 &lt;b&gt;AccNo:&lt;/b&gt; 0001045810-26-000001
&lt;br&gt;Item 2.02: Results of Operations and Financial Condition
</summary>
<updated>2026-12-03T16:10:00-05:00</updated>
<category scheme="https://www.sec.gov/" label="form type" term="8-K"/>
<id>urn:tag:sec.gov,2008:accession-number=0001045810-26-000001</id>
</entry>
<entry>
<title>8-K - ROUTINE CO (0000000001) (Filer)</title>
<link rel="alternate" href="https://www.sec.gov/x"/>
<summary type="html">&lt;b&gt;Filed:&lt;/b&gt; 2026-12-03 &lt;b&gt;AccNo:&lt;/b&gt; 0000000001-26-000002
&lt;br&gt;Item 7.01: Regulation FD Disclosure
</summary>
<updated>2026-12-03T15:00:00-05:00</updated>
<category term="8-K"/>
<id>urn:tag:sec.gov,2008:accession-number=0000000001-26-000002</id>
</entry>
<entry>
<title>8-K/A - AMENDED CORP (0000000002) (Filer)</title>
<link rel="alternate" href="https://www.sec.gov/y"/>
<summary type="html">&lt;b&gt;Filed:&lt;/b&gt; 2026-12-03 &lt;b&gt;AccNo:&lt;/b&gt; 0000000002-26-000003
&lt;br&gt;Item 2.02: Results of Operations
</summary>
<updated>2026-12-03T14:00:00-05:00</updated>
<category term="8-K/A"/>
<id>urn:tag:sec.gov,2008:accession-number=0000000002-26-000003</id>
</entry>
<entry>
<title>10-Q - QUARTERLY CORP (0000000003) (Filer)</title>
<link rel="alternate" href="https://www.sec.gov/z"/>
<summary type="html">&lt;b&gt;Filed:&lt;/b&gt; 2026-12-03 &lt;b&gt;AccNo:&lt;/b&gt; 0000000003-26-000004
</summary>
<updated>2026-12-03T13:00:00-05:00</updated>
<category term="10-Q"/>
<id>urn:tag:sec.gov,2008:accession-number=0000000003-26-000004</id>
</entry>
</feed>`

func TestParseEdgarAtomKeepsOnlyMaterialEightKs(t *testing.T) {
	now := time.Date(2026, 12, 4, 0, 0, 0, 0, time.UTC)
	events, err := ParseEdgarAtom([]byte(edgarFixture), now)
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("kept %d events, want 2 (the 8.01 and the 2.02): %+v", len(events), events)
	}
	first := events[0]
	if first.Accession != "0000950103-26-018828" {
		t.Fatalf("accession %q", first.Accession)
	}
	if first.CIK != "0000723254" || first.Company != "CINTAS CORP" {
		t.Fatalf("identity %q / %q", first.Company, first.CIK)
	}
	if !first.FiledAt.Equal(time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("filed at %v", first.FiledAt)
	}
	if len(first.ItemCodes) != 2 || first.ItemCodes[0] != "8.01" || first.ItemCodes[1] != "9.01" {
		t.Fatalf("item codes %v", first.ItemCodes)
	}
	if events[1].CIK != "0001045810" || events[1].ItemCodes[0] != "2.02" {
		t.Fatalf("second event %+v", events[1])
	}
}

func TestParseEdgarAtomRefusesAPayloadThatIsNotAFeed(t *testing.T) {
	if _, err := ParseEdgarAtom([]byte(`{"error":"rate limited"}`), time.Now()); err == nil {
		t.Fatal("a JSON error page was accepted as a feed")
	}
}

// Every material item is news; 7.01 and 9.01 alone are not.
func TestMaterialItemCodes(t *testing.T) {
	cases := map[string]bool{
		"1.01": true, "2.02": true, "4.02": true, "5.02": true, "8.01": true,
		"7.01": false, "9.01": false, "3.02": false,
	}
	for code, want := range cases {
		ev := Event{ItemCodes: []string{code}}
		if ev.Material() != want {
			t.Errorf("item %s: material=%v, want %v", code, ev.Material(), want)
		}
	}
}
