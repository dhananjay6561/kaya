package chat

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBursts(t *testing.T) {
	answer := "Makhani Darbar wali dal makhani le le, ₹100 mein aa jaati hai aur 20 min mein pahunch jaati hai. HSR mein sabse sasti yahi mili, aur reviews bhi ache hain, 4.3 rating hai."
	tips := "Checkout pe coupon dekh lena, kabhi kabhi free delivery bhi milti hai. Aur raat 10 ke baad wait time badh jaata hai, toh jaldi order kar."
	offer := "Chaho toh 8 baje ka reminder laga doon?"
	list := "Options:\n\n- Makhani Darbar, ₹100\n\n- Punjabi Rasoi, ₹140\n\n- Zepto Cafe, ₹129"
	long := strings.Repeat("bahut lamba jawab hai yeh, ", 16)
	wrapped := "1. *Fixed deposit*\n   Safe hai, lekin 7 % mein inflation ke baad kuch khaas nahi bachta, aur interest pe tax bhi lagta hai.\n\n2. *Debt mutual fund*\n   Thoda zyada return, liquidity achi, lekin market ke saath thoda upar neeche hota hai.\n\n3. *RBI floating rate bonds*\n   Rate har chhe mahine badalta hai, sarkari guarantee hai, saat saal ka lock-in."
	titled := "Mrs. Sharma ne bola ki society ki meeting Sunday ko hai aur sabko aana hai, Prof. Iyer bhi aayenge aur maintenance ka naya hisaab dikhayenge, approx. Saare flats ka kharcha badhega, Govt. Notice ke hisaab se water tax bhi badh gaya hai, toh meeting mein jaana zaroori hai warna decision tumhare bina ho jayega aur baad mein complain karne ka koi fayda nahi hoga, isliye time pe pahunch jana."
	hindiFirst := "कल सुबह की मीटिंग दस बजे है और सबको समय पर पहुँचना है, क्योंकि क्लाइंट भी आ रहे हैं और उन्हें नया डिज़ाइन दिखाना है, फिर दोपहर में बजट पर बात होगी और शाम तक सबको अपने हिस्से का काम बताना है।"
	hindiSecond := "प्रेज़ेंटेशन आज रात तक तैयार कर लेना और स्लाइड्स मुझे भेज देना ताकि मैं एक बार देख लूँ, और अगर कुछ बदलना हो तो सुबह से पहले हो जाए, और हाँ प्रिंटर में कागज़ भी डाल देना क्योंकि कल सुबह सबको हैंडआउट चाहिए होंगे।"
	hindi := hindiFirst + " " + hindiSecond
	wrapUp := "*Bottom line:* Agar FD ka interest rate tax ke baad inflation se zyada nahi hai, toh tumhara paisa real terms mein ghat raha hai. Isse bachne ke liye higher-return, low-tax ya inflation-linked options ka mix dekh sakte ho, jaise RBI ke floating rate bonds."
	running := "Start tiny: set a five minute alarm, lace up, and just step out of the door. Treat it like a coffee break you never skip, even when you are tired. Put your shoes by the door so you cannot ignore them. Pick a playlist that ends right when you are done. Log each run in a note and reward yourself after a week, maybe with the breakfast you have been craving. Once it feels automatic, add a minute or two."
	abbreviated := "Makhani Darbar ki dal makhani lagbhag Rs. 100 ki hai aur Punjabi Rasoi wali approx. 140 ki, dono HSR mein deliver karte hain aur dono ki rating achi hai, lekin Makhani Darbar jaldi pahunchta hai aur portion bhi bada hota hai, e.g. Saturday raat ko bhi 25 min mein aa gaya tha, Dr. Rao wale building ke paas se, toh wahi le le, aur saath mein do butter naan bhi mangwa lena kyunki unke naan bhi kaafi famous hain."
	for _, tc := range []struct {
		name             string
		body, head, tail string
		want             []string
	}{
		{name: "short", body: "Haan, kal 5 baje.\n\nAur kuch?", want: []string{"Haan, kal 5 baje.\n\nAur kuch?"}},
		{name: "one paragraph with no sentence to split at", body: long, want: []string{strings.TrimSpace(long)}},
		{
			name: "one long paragraph halves at the sentence nearest its middle",
			body: running,
			want: []string{
				"Start tiny: set a five minute alarm, lace up, and just step out of the door. Treat it like a coffee break you never skip, even when you are tired. Put your shoes by the door so you cannot ignore them.",
				"Pick a playlist that ends right when you are done. Log each run in a note and reward yourself after a week, maybe with the breakfast you have been craving. Once it feels automatic, add a minute or two.",
			},
		},
		{name: "abbreviations are not sentence ends", body: abbreviated, want: []string{abbreviated}},
		{
			name: "list items that run over two lines stay together",
			body: "Haan, kuch options hain.\n\n" + wrapped,
			want: []string{"Haan, kuch options hain.", wrapped},
		},
		{
			name: "long links alone never split a short answer", body: "Haan, mil gaya.\n\nDekh lo.",
			head: "https://www.zomato.com/bangalore/makhani-darbar-hsr-layout/order?utm_source=search&utm_medium=web&utm_campaign=x\nhttps://www.swiggy.com/restaurants/makhani-darbar-hsr-layout-bangalore-123456?ref=search&q=dal",
			want: []string{"Haan, mil gaya.\n\nDekh lo.\n\nhttps://www.zomato.com/bangalore/makhani-darbar-hsr-layout/order?utm_source=search&utm_medium=web&utm_campaign=x\nhttps://www.swiggy.com/restaurants/makhani-darbar-hsr-layout-bangalore-123456?ref=search&q=dal"},
		},
		{name: "titles are not sentence ends", body: titled, want: []string{titled}},
		{name: "a danda ends a sentence", body: hindi, want: []string{hindiFirst, hindiSecond}},
		{
			name: "a wrap-up after a numbered list",
			body: "Seedha asar real return pe padta hai.\n\n1. *Nominal vs real* – 7 % FD aur 5 % inflation matlab real 2 %.\n\n2. *Tax* – interest pe slab se tax lagta hai.\n\n" + wrapUp,
			want: []string{"Seedha asar real return pe padta hai.\n\n1. *Nominal vs real* – 7 % FD aur 5 % inflation matlab real 2 %.\n\n2. *Tax* – interest pe slab se tax lagta hai.", wrapUp},
		},
		{name: "two blocks", body: answer + "\n\n" + tips, want: []string{answer, tips}},
		{name: "answer, then tips and offer", body: answer + "\n\n" + tips + "\n\n" + offer, want: []string{answer, tips + "\n\n" + offer}},
		{
			name: "two messages under 600 characters, cut where they come out even", body: answer + "\n\n" + tips + "\n\n" + tips + "\n\n" + offer,
			want: []string{answer + "\n\n" + tips, tips + "\n\n" + offer},
		},
		{
			name: "three messages from 600 characters", body: answer + "\n\n" + tips + "\n\n" + long,
			want: []string{answer, tips, strings.TrimSpace(long)},
		},
		{
			name: "links and notes with the answer, cut short at the end", body: answer + "\n\n" + tips + "\n\n" + offer,
			head: "https://www.zomato.com/x\nReminder set for Sat 6 Dec, 20:00", tail: cutShort,
			want: []string{answer + "\n\nhttps://www.zomato.com/x\nReminder set for Sat 6 Dec, 20:00", tips + "\n\n" + offer + "\n\n" + cutShort},
		},
		{
			name: "one message keeps today's order", body: "Haan.", head: "https://a.example", tail: cutShort,
			want: []string{"Haan.\n\n" + cutShort + "\n\nhttps://a.example"},
		},
		{name: "a list stays whole after its colon", body: answer + "\n\n" + list + "\n\n" + offer, want: []string{answer, list + "\n\n" + offer}},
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
			want: []string{answer, "```\nfirst\n\nsecond\n```\n\n" + tips},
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

func TestEvenBalancesEveryMessageAndAvoidsTinyOnes(t *testing.T) {
	block := func(n int) string { return strings.Repeat("x", n) }
	got := even([]string{block(100), block(100), block(100), block(100), block(900)}, 3)
	if len(got) != 3 || len(got[0]) != 202 || len(got[1]) != 202 || len(got[2]) != 900 {
		t.Fatalf("got lengths %d", lengths(got))
	}
	got = even([]string{block(10), block(590), block(10)}, 3)
	if len(got) != 2 {
		t.Fatalf("a three-way split with a tiny message should be two, got lengths %d", lengths(got))
	}
}

func TestBurstsStaysFastOnManyShortParagraphs(t *testing.T) {
	body := strings.TrimSuffix(strings.Repeat("ok.\n\n", 1600), "\n\n")
	started := time.Now()
	if got := Bursts(body, "", ""); len(got) != 3 || strings.Join(got, "\n\n") != body {
		t.Fatalf("got %d messages", len(got))
	}
	if took := time.Since(started); took > 2*time.Second {
		t.Fatalf("took %s", took)
	}
}

func lengths(parts []string) []int {
	out := make([]int, len(parts))
	for i, p := range parts {
		out[i] = len(p)
	}
	return out
}
