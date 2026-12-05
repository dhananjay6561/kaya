package chat

import (
	"reflect"
	"strings"
	"testing"
)

func TestBursts(t *testing.T) {
	answer := "Makhani Darbar wali dal makhani le le, ₹100 mein aa jaati hai aur 20 min mein pahunch jaati hai. HSR mein sabse sasti yahi mili, aur reviews bhi ache hain, 4.3 rating hai."
	tips := "Checkout pe coupon dekh lena, kabhi kabhi free delivery bhi milti hai. Aur raat 10 ke baad wait time badh jaata hai, toh jaldi order kar."
	offer := "Chaho toh 8 baje ka reminder laga doon?"
	list := "Options:\n\n- Makhani Darbar, ₹100\n\n- Punjabi Rasoi, ₹140\n\n- Zepto Cafe, ₹129"
	long := strings.Repeat("Bahut lamba jawab hai yeh. ", 12)
	for _, tc := range []struct {
		name             string
		body, head, tail string
		want             []string
	}{
		{name: "short", body: "Haan, kal 5 baje.\n\nAur kuch?", want: []string{"Haan, kal 5 baje.\n\nAur kuch?"}},
		{name: "one paragraph", body: long, want: []string{strings.TrimSpace(long)}},
		{name: "two blocks", body: answer + "\n\n" + tips, want: []string{answer, tips}},
		{name: "answer, tips, offer", body: answer + "\n\n" + tips + "\n\n" + offer, want: []string{answer, tips, offer}},
		{
			name: "details together", body: answer + "\n\n" + tips + "\n\n" + tips + "\n\n" + offer,
			want: []string{answer, tips + "\n\n" + tips, offer},
		},
		{
			name: "long last block stays with the details", body: answer + "\n\n" + tips + "\n\n" + long,
			want: []string{answer, tips + "\n\n" + strings.TrimSpace(long)},
		},
		{
			name: "links and notes with the answer, cut short at the end", body: answer + "\n\n" + tips + "\n\n" + offer,
			head: "https://www.zomato.com/x\nReminder set for Sat 6 Dec, 20:00", tail: cutShort,
			want: []string{answer + "\n\nhttps://www.zomato.com/x\nReminder set for Sat 6 Dec, 20:00", tips, offer + "\n\n" + cutShort},
		},
		{
			name: "one message keeps today's order", body: "Haan.", head: "https://a.example", tail: cutShort,
			want: []string{"Haan.\n\n" + cutShort + "\n\nhttps://a.example"},
		},
		{name: "a list stays whole after its colon", body: answer + "\n\n" + list + "\n\n" + offer, want: []string{answer, list, offer}},
		{
			name: "a list never splits", body: "- " + answer + "\n\n- " + tips + "\n\n- " + offer,
			want: []string{"- " + answer + "\n\n- " + tips + "\n\n- " + offer},
		},
		{
			name: "a bare link stays with its paragraph", body: answer + "\n\nhttps://www.zomato.com/x\n\n" + tips,
			want: []string{answer + "\n\nhttps://www.zomato.com/x", tips},
		},
		{
			name: "code stays whole", body: answer + "\n\n```\nfirst\n\nsecond\n```\n\n" + tips,
			want: []string{answer, "```\nfirst\n\nsecond\n```", tips},
		},
		{
			name: "an open fence keeps the rest together", body: answer + "\n\n```\n" + tips + "\n\n" + offer,
			want: []string{answer, "```\n" + tips + "\n\n" + offer},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := Bursts(tc.body, tc.head, tc.tail)
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("got %q\nwant %q", got, tc.want)
			}
		})
	}
}

func TestBurstsNeverCutAParagraph(t *testing.T) {
	paras := []string{
		strings.Repeat("Pehla hissa, ek lambi line. ", 5),
		strings.Repeat("Doosra hissa, aur lamba. ", 6),
		"Teesra.",
		strings.Repeat("Chautha, sabse lamba hissa. ", 8),
		"Bas itna hi.",
	}
	for i := range paras {
		paras[i] = strings.TrimSpace(paras[i])
	}
	body := strings.Join(paras, "\n\n")
	got := Bursts(body, "", "")
	if len(got) < 2 || len(got) > 3 {
		t.Fatalf("got %d messages, want 2 or 3", len(got))
	}
	if strings.Join(got, "\n\n") != strings.TrimSpace(body) {
		t.Fatalf("the messages do not add up to the answer:\n%q", got)
	}
	for _, msg := range got {
		for _, p := range strings.Split(msg, "\n\n") {
			found := false
			for _, want := range paras {
				found = found || strings.TrimSpace(want) == p
			}
			if !found {
				t.Fatalf("message part %q is not a whole paragraph", p)
			}
		}
	}
}
