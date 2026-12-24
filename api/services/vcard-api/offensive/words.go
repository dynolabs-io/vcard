package offensive

// words is what In looks for: slurs, sexual insults and threats, for all
// languages together. To add one, write it here as one writes it properly.
//
//   - Capital letters, accents, 0 for o, 1 for i, repeated letters and "w.o r-d"
//     letter by letter are found by themselves.
//   - Only whole words are found: each form ("word", "words") is an entry of its own.
//   - An entry may be a few words. Use that for a word that is an insult only
//     with others around it: "you slut", for "slut" is the end of something in Swedish.
//   - It counts in every language, also without accents. So these are not here:
//     "sik" is "sık" (often) and "pic" a picture, "Kike" and "Ibne" are names,
//     "retard" is a delay in French, "كسمك" can be "like a fish".
//   - If in doubt leave it out. Put the ordinary words that look like the new one
//     into TestOrdinaryWords.
var words = []string{
	// English
	"fuck", "fucks", "fucked", "fucker", "fuckers", "fucking", "fuckin", "fuckface",
	"motherfucker", "motherfuckers", "motherfucking",
	"cunt", "cunts", "whore", "whores", "asshole", "assholes", "arsehole", "arseholes",
	"cocksucker", "cocksuckers", "dickhead", "dickheads", "suck my dick", "suck my cock", "show me your tits",
	"son of a bitch", "sons of bitches", "you bitch", "stupid bitch", "dumb bitch",
	"you slut", "stupid slut", "dirty slut", "you retard", "piece of shit", "eat shit",
	"nigger", "niggers", "nigga", "niggas", "faggot", "you faggots", "raghead", "ragheads", "towelhead", "towelheads",
	"kill yourself", "hope you die", "rape you",
	"i'll kill you", "i will kill you", "i'm going to kill you", "i am going to kill you", "i'm gonna kill you",

	// Turkish
	"orospu", "orospular", "orospunun", "orospusun", "orospu çocuğu",
	"siktir", "siktirgit", "sikeyim", "sikerim", "sikerler", "sikeceğim",
	"amına koyayım", "amına koyim", "amına koyarım", "amına koduğum", "amına koduğumun",
	"amınakoyayım", "amınakoyim", "amınakoyarım", "ananın amı", "ananın amına", "ananı avradını",
	"amcık", "amcıklar", "yarrak", "yarrağı", "yarrağım", "yarrağımı", "götveren", "götverenler",
	"piç kurusu", "piç kuruları", "pezevenk", "pezevenkler", "kahpe", "kahpeler", "şerefsiz", "şerefsizler",
	"seni ibne", "ulan ibne", "ibne herif", "ibneler",
	"seni öldürürüm", "öldürürüm seni", "seni öldüreceğim", "öldüreceğim seni", "gebertirim", "geberteceğim",

	// Arabic, also in Latin letters
	"كس أمك", "كس أختك", "شرموطة", "الشرموطة", "قحبة", "القحبة", "يا عاهرة", "ابن العاهرة",
	"سأقتلك", "راح أقتلك",
	"sharmuta", "sharmouta", "sharmoota", "kos omak", "kosomak", "kus umak",

	// Persian
	"کسکش", "مادرجنده", "مادر جنده", "مادرقحبه",

	// Hindi and Urdu
	"madarchod", "maderchod", "behenchod", "bhenchod", "bhosdike", "مادرچود",

	// Russian
	"пидорас", "пидорасы", "пидор", "пидоры", "нахуй", "на хуй", "хуесос", "блядь", "шлюха", "шлюхи", "ёбаный",
	"я тебя убью", "убью тебя",
}
