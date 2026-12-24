package offensive

// words is what In looks for: slurs, sexual insults and threats, for all
// languages together. To add one, write it here as one writes it properly.
//
//   - Capital letters, accents, 0 for o, 1 for i, repeated letters and "w.o r-d"
//     letter by letter are found by themselves, and so are the short forms of
//     "you are", "i will" and "i am" ("you're", "youre", "ur").
//   - Only whole words are found: each form ("word", "words") is an entry of its own.
//   - An entry may be a few words. Use that for a word that is an insult only
//     with others around it: "you slut", for "slut" is the end of something in Swedish.
//   - It counts in every language, also without accents. So these are not here:
//     "sik" is "sık" (often) and "pic" a picture, "Kike" and "Ibne" are names,
//     "retard" is a delay in French, "كسمك" can be "like a fish", "dick head" is
//     "Dick, Head of Sales", "faggots" are a dish, "FAG" makes ball bearings, "siktiğim" is "sıktığım" (that I
//     pressed), "behen chod" can be "sister, leave it".
//   - If in doubt leave it out. Put the ordinary words that look like the new one
//     into TestOrdinaryWords.
var words = []string{
	// English
	"fuck", "fucks", "fucked", "fucker", "fuckers", "fucking", "fuckin", "fuckface",
	"fuckyou", "fuckoff", "fuckhead", "fuckheads", "fucktard", "fucktards",
	"motherfucker", "motherfuckers", "motherfucking", "motherfuckin",
	"cunt", "cunts", "whore", "whores", "asshole", "assholes", "arsehole", "arseholes",
	"cocksucker", "cocksuckers", "cock sucker", "cock suckers", "dickhead", "dickheads", "suck my dick", "suck my cock", "show me your tits",
	"son of a bitch", "sons of bitches", "you bitch", "you bitches", "you are a bitch", "your a bitch", "you are such a bitch",
	"you little bitch", "stupid bitch", "stupid bitches", "dumb bitch", "fat bitch", "ugly bitch", "filthy bitch", "crazy bitch", "shut up bitch", "die bitch",
	"you slut", "you sluts", "you are a slut", "your a slut", "you are such a slut",
	"stupid slut", "dirty slut", "ugly slut", "filthy slut", "cheap slut",
	"you retard", "you retards", "you are a retard", "your a retard", "you are retarded", "stupid retard",
	"piece of shit", "eat shit",
	"nigger", "niggers", "nigga", "niggas", "faggot", "you faggots", "you are faggots",
	"raghead", "ragheads", "towelhead", "towelheads",
	"you are a kike", "you are a gook", "you are a chink", "you are a spic", "you are a paki", "you are a tranny", "dirty kike",
	"kill yourself", "hope you die", "rape you",
	"i will kill you", "i am going to kill you", "i am gonna kill you", "i want to kill you",
	"we will kill you", "we'll kill you", "we are going to kill you", "we're going to kill you",
	"i will murder you", "i am going to murder you",

	// Turkish
	"orospu", "orospular", "orospunun", "orospusun", "orospu çocuğu", "orospuçocuğu",
	"siktir", "siktirgit", "siktirin gidin", "sikeyim", "sikerim", "sikerler", "sikeceğim", "sikecem", "sikicem", "siktiğimin", "ananı siktim", "ananı sikim", "ananı sikiyim",
	"amına koyayım", "amına koyim", "amına koyarım", "amına koyacağım", "amına koyduğum", "amına koyduğumun",
	"amına koduğum", "amına koduğumun", "amına koduğumunun", "amına kodumun", "amına sokayım", "amına sokarım",
	"amınakoyayım", "amınakoyim", "amınakoyarım", "amınakoydum", "amınakoyduğum", "amınakoyduğumun",
	"amınakodum", "amınakoduğum", "amınakoduğumun", "amınakodumun", "ananın amı", "ananın amına", "ananı avradını",
	"amcık", "amcıklar", "yarrak", "yarrağı", "yarrağım", "yarrağımı", "götveren", "götverenler",
	"piç kurusu", "piç kuruları", "pezevenk", "pezevenkler", "pezevenksin", "pezevengin",
	"kahpe", "kahpeler", "kahpesin", "kahpenin", "şerefsiz", "şerefsizler", "şerefsizsin", "şerefsizsiniz", "şerefsizin",
	"seni ibne", "ulan ibne", "ibne herif", "ibneler", "ibnesin",
	"seni öldürürüm", "öldürürüm seni", "seni öldüreceğim", "öldüreceğim seni", "seni öldürecem", "seni öldürücem",
	"gebertirim", "geberteceğim", "geberticem",

	// Arabic, also in Latin letters
	"كس أمك", "كس أختك", "شرموطة", "الشرموطة", "قحبة", "القحبة", "يا عاهرة", "أنت عاهرة", "انتي عاهرة", "ابن العاهرة", "ابن الكلب",
	"سأقتلك", "راح أقتلك", "رح أقتلك", "هقتلك", "هاقتلك",
	"sharmuta", "sharmouta", "sharmoota", "kos omak", "kosomak", "kus umak", "kess emmak", "koss emmak", "kess ommak", "qahba",

	// Persian
	"کسکش", "مادرجنده", "مادر جنده", "مادرقحبه",

	// Hindi and Urdu
	"madarchod", "madar chod", "maderchod", "behenchod", "bhenchod", "bhosdike", "مادرچود",
	"मादरचोद", "बहनचोद", "भेनचोद",

	// Russian
	"пидорас", "пидорасы", "пидарас", "пидарасы", "пидор", "пидоры", "нахуй", "хуй", "хуйло", "хуесос", "пизда", "пизду",
	"блядь", "блять", "шлюха", "шлюхи", "ты сука", "ёбаный", "ёб твою мать",
	"я тебя убью", "убью тебя",
}

// onlyAsWritten are entries that are something else without a Turkish keyboard:
// "Adini Amina koydum" is "I named her Amina".
var onlyAsWritten = []string{"amına koydum", "amına kodum"}
