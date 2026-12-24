package offensive

import (
	"strings"
	"testing"
	"unicode"
)

func TestEveryListedWordIsFound(t *testing.T) {
	for _, w := range words {
		letters := strings.Split(strings.ReplaceAll(w, " ", ""), "")
		for _, text := range []string{
			w, strings.ToUpper(w), strings.ToUpperSpecial(unicode.TurkishCase, w),
			"Hello, " + w + "!", "(" + w + ")", "x\n" + w + "\ny",
			strings.Join(letters, " "), "x " + strings.Join(letters, ".") + ".",
			w + strings.Repeat(letters[len(letters)-1], 3),
			strings.NewReplacer("o", "0", "i", "1").Replace(w),
			strings.NewReplacer("ı", "i", "ğ", "g", "ş", "s", "ç", "c", "ö", "o", "ü", "u").Replace(w),
		} {
			if !In(text) {
				t.Errorf("%q is not found in %q", w, text)
			}
		}
	}
}

func TestOffensiveTexts(t *testing.T) {
	for _, text := range []string{
		"Fuck you", "FUCK YOU!!!", "fuuuuck you", "f u c k you", "f.u.c.k", "f-u-c-k", "F U C K Y O U", "fück", "fu\u0308ck", "fu\u200bck", "fuck@you.example",
		"you are a niggggger", "n1gger", "wh0re", "a$$ asshole", "just kill yourself", "I’ll kill you", "ill kill you", "I'm going to kill you.",
		"You are a bitch", "You're a bitch!", "you’re a bitch", "YOUR A BITCH", "youre a bitch", "ur a bitch", "fat bitch", "shut up, bitch",
		"you are a slut", "You're a slut", "you are a retard", "youre a retard", "You are faggots", "fucking faggots", "a whore's son", "Fuckyou",
		"I'm gonna kill you", "im going to kill you", "We'll kill you", "I will murder you", "I'll murder you", "i want to kill you", "you're a kike",
		"SİKTİR GİT", "SIKTIR GIT", "s1kt1r", "siktiiiir", "s i k t i r", "orospu çocuğu", "OROSPU ÇOCUĞU", "0r0spu", "piç kurusu", "pic kurusu", "PİÇ KURUSU",
		"amına koyayım", "amina koyayim", "AMINA KOYAYIM", "aminakoyim", "seni oldururum", "Şerefsiz!", "serefsiz",
		"amına koyduğum", "Amına koyduğumun çocuğu", "AMINA KOYDUĞUMUN", "amina koydugumun", "amına kodumun", "amina kodumun yeri", "amına koydum", "amına kodum",
		"You little bitch", "siktirin gidin", "ananı sikiyim", "amına koyacağım", "amına koduğumunun",
		"siktiğimin herifi", "SİKTİĞİMİN", "ananı siktim", "anani siktim", "amına sokayım", "orospu'nun", "Şerefsiz’sin",
		"يا شرموطه", "شـرمـوطـة", "شَرْمُوطَة", "كس امك", "کس امک", "کس\u200cکش", "Koss ommak", "иди НАХУЙ", "иди на хуй", "ебаный", "мать твою, ХУЙ", "मादरचोद!", "तू मादरचोद है",
	} {
		if !In(text) {
			t.Errorf("%q is not found", text)
		}
	}
	if !In("Bob", "", "whore") || In() || In("", " ", "...") {
		t.Error("one of several texts, or none")
	}
	if !In(strings.Repeat("𝒶", 1994) + " whore") {
		t.Error("not found at the end of the longest message")
	}
}

// What people really write or are called. A new word in the list that hits one of
// these hides a contact without a reason.
func TestOrdinaryWords(t *testing.T) {
	for _, text := range []string{
		// Names
		"Dick", "Dick Cheney", "Dick's", "Dickens", "Dickinson", "Dickhaut", "Moby Dick", "Philip K. Dick", "Cockburn", "Hancock", "Peacock", "Babcock", "Woodcock", "Alcock",
		"Joe Cocker", "Hitchcock", "Amina", "AMINA", "Aminata", "Amine", "Sikorsky", "Sikorski", "Sikandar", "Siker", "Park Sik", "Fuchs", "Fukuda", "Phuc", "Phúc", "Fock",
		"Kunt", "Kuntz", "Kunz", "Cüneyt", "Cunningham", "Niggemann", "Nigel", "Nigella", "Kike", "Ibne Safi", "Ibn-e Sina", "Gaylord", "Randi", "Pichler", "Titus", "Wang", "Hooker",
		"Şık", "Şefik", "Sıtkı", "Sıddık", "Amcaoğlu", "Göthe", "Oruç", "Hoare", "Faggioli", "Raghed", "Asshoff", "Slutsky", "Analise", "Cassandra", "S. I. K. Lee",
		// Places
		"Scunthorpe", "Essex", "Sussex", "Middlesex", "Penistone", "Lightwater", "Clitheroe", "Fukuoka", "Phuket", "Niger", "NIGER", "Nigeria", "Nigerian", "Montenegro", "Bitche",
		"Kos", "Omak, Washington", "Göttingen", "Kaltak", "Şikago",
		// Companies, trades and other words
		"analyst", "analysis", "assistant", "assessment", "associate", "assassin", "class", "compass", "bass", "document", "cumulative", "magna cum laude", "circumstances", "title",
		"Who're you meeting at the fair?", "I have two colleagues who're interested in your product.", "We help founders who’re raising money", "WHO'RE WE?",
		"You're a star", "You are a retailer", "Are you Kike from Madrid?", "Dick, Head of Sales", "You are a FAG distributor, right?", "Our bitch has five puppies", "faggots in gravy",
		"therapist", "The Rapist", "grape", "rapeseed", "cockpit", "cocktail", "shuttlecock", "scrapbook", "snigger", "shiitake", "Matsushita", "swank", "FCUK", "PIC", "Send me a pic", "I got it", "sextant",
		"chink in the armour", "Dyke Engineering", "Maine Coon", "a wetback fireplace", "The heat will kill you", "How do I kill a process?", "Break a leg",
		"Fagott", "Retard de livraison", "Slut", "till slut", "siker", "sikerült", "sikereim", "Pust",
		// Turkish
		"sık sık", "SIK SIK", "sik sik", "çok sık görüşürüz", "sıkıntı", "sıkıntı yok", "sikinti yok", "sıkı", "sıkıcı", "sıkıştı", "sıktır", "canım sıkıldı", "canimi sikti", "elini sıkarım",
		"bu çok şıktır", "BU ÇOK ŞIKTIR", "şıklık", "şık bir takım", "amca", "amcam", "amcacığım", "piç", "göt", "got", "götürürüm", "gotik", "yarar", "yarın", "yarak", "kahve", "kahveler", "şeref", "şerefe",
		"Canınızı sıktığım için özür dilerim", "Caninizi siktigim icin ozur dilerim", "Adini Amina koydum", "Amina, kodum çalışmıyor", "Amina'nın kartı",
		"Adını Amina koydum", "Adını Amina koyarım", "öldürücü", "Seni ararım", "fahiş fiyat", "ananın adı", "anneannem", "piknik",
		// Arabic and Persian
		"كسكس", "كسمك في الماء", "وأعز جنده", "هر کس", "هیچ کس", "شرطة", "مرحبا", "شرمساری", "أحمد القحطاني", "ساق تلك الشجرة", "مادر", "جناب",
		// Hindi and Marathi
		"मदर टेरेसा", "मेरी बहन", "मी दरच दिला", "Behen, chod do",
		// Russian
		"Хуэй", "Блюдо", "тебя", "нахожу", "сука", "ублажать", "шляпа",
		// Contact details
		"+90 500 101 11 11", "1 0 1 0", "sik@example.com", "a.s.sikorsky@essex.example",
		"Merhaba, kartınızı fuarda aldım. Sizinle sık sık çalışan amcam Dick Hancock selam söyledi, sıkıntı olursa arayın.",
		"Hi, I am an analyst from Scunthorpe, my assistant Amina will call you. Can you quote for 100 classic cocktail glasses?",
	} {
		if In(text) {
			t.Errorf("%q is found", text)
		}
	}
}
