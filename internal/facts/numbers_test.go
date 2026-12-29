package facts

import (
	"testing"
)

func otherNumbers(a, b string) bool {
	return otherFigures(readClaim(a).figures, readClaim(b).figures)
}

func checkNumbers(t *testing.T, want bool, pairs [][2]string) {
	t.Helper()

	for _, p := range pairs {
		for _, q := range [][2]string{p, {p[1], p[0]}} {
			if otherNumbers(q[0], q[1]) != want {
				t.Errorf("%q and %q: other numbers %v, want %v\n%+v\n%+v", q[0], q[1], !want, want, readClaim(q[0]).figures, readClaim(q[1]).figures)
			}
		}
	}
}

func TestOneNumberWrittenTwoWaysIsOne(t *testing.T) {
	for name, pairs := range map[string][][2]string{
		"magnitudes": {
			{"1.5M users", "1.5 million users"}, {"1.5M users", "1,500,000 users"}, {"1.5 million", "1,5 млн"}, {"1.5m users", "1.5 million users"},
			{"2k requests", "2,000 requests"}, {"2k requests", "2 тыс. запросов"}, {"2 тысячи", "2000"}, {"1 thousand", "1,000"},
			{"3B parameters", "3 billion parameters"}, {"3B", "3 млрд"}, {"3 миллиарда", "3 млрд"}, {"42 млн. человек", "42 million people"},
			{"38,4 тыс. человек", "38 400 people"}, {"5-7 million", "5 million to 7 million"}, {"1.5T", "1,5 трлн"},
			{"a $5-million grant", "a $5 million grant"}, {"5-миллионный город", "город с 5 млн жителей"}, {"5.97×10²⁴ kg", "5,97·10^24 кг"}, {"10⁻⁵", "0.00001"},
		},
		"separators": {
			{"10 000", "10000"}, {"10 000", "10,000"}, {"10\u00a0000", "10\u202f000"}, {"10_000", "10'000"},
			{"1 500 000", "1,500,000"}, {"1.500.000", "1500000"}, {"1,234.5", "1 234,5"},
			{"3,5", "3.5"}, {"0,125", "0.125"}, {"3,50 м", "3.5 m"}, {"4.0", "4"}, {"p < .05", "p < 0.05"},
		},
		"units": {
			{"2 km", "2000 m"}, {"2ms", "2 ms"}, {"2 мс", "0.002 s"}, {"0,002 с", "2 ms"}, {"5 с половиной", "5"}, {"60 months", "5 years"}, {"24 часа", "1 день"}, {"5-year plan", "5 лет"},
			{"10-километровый", "10 km"}, {"1,5 кг", "1500 grams"}, {"16 ГБ", "16GB"}, {"3.0 GHz", "3 ГГц"}, {"5 кВт·ч", "5 kWh"},
			{"500 km2", "500 кв. км"}, {"500 square kilometres", "500 км²"}, {"1 ha", "10 000 m²"}, {"5 m/s", "18 km/h"}, {"20 km per hour", "20 км в час"},
			{"100 Мбит/с", "100 Mbps"}, {"−5 °C", "минус 5 градусов"}, {"5x faster", "5 times faster"}, {"214 metres", "214"}, {"from 2 to 5 km", "2–5 км"},
			{"2½ years", "2.5 years"}, {"at 10am", "at 10 a.m."}, {"300 л.с.", "300 hp"}, {"12 nautical miles", "12 морских миль"},
		},
		"percentages": {{"50%", "50 percent"}, {"50 %", "50 процентов"}, {"50 per cent", "50%"}, {"50% of users", "0.5 of users"}, {"12,5%", "0.125"}},
		"money": {{"$5 million", "5 million dollars"}, {"$5m", "5 млн долларов"}, {"3 млрд руб.", "₽3 billion"}, {"USD 5", "$5"}, {"EUR300 million", "€300 million"}, {"US$5", "5 US dollars"}, {"≈$5", "$5"}, {"≈US$5", "$5"}, {"cost≈$5 million", "cost $5 million"}, {"$20 per month", "20 долларов в месяц"},
			{"$20/mo", "$20 monthly"}, {"500 руб./мес.", "500 рублей в месяц"}, {"£5 million", "5 million pounds"}, {"€5–7 million", "5 to 7 million euros"}},
		"dates": {
			{"10 September 2024", "2024-09-10"}, {"September 10, 2024", "10.09.2024"}, {"10 сентября 2024 года", "10 September 2024"}, {"the 3rd of April 2017", "3 апреля 2017 г."},
			{"in 1911", "in October 1911"}, {"в 2018 г.", "in 2018"}, {"в 2018-м", "since 2018"}, {"Founded: 2018", "founded in 2018"},
			{"in the 1990s", "в 1990-х годах"}, {"in the 90s", "в 90-е годы"}, {"in the 1990s", "in 1995"}, {"in the 18th century", "в XVIII веке"}, {"в 18 веке", "in 1750"}, {"XIX в.", "19-й век"},
			{"in 753 BC", "в 753 году до н. э."}, {"в 988 г.", "в 988 году"}, {"в 753 г. до н. э.", "753 BC"}, {"за 2018 г. выросла", "за 2018 год"}, {"около 1400 г", "1,4 кг"}, {"основан в 1683 г.", "founded in 1683"}, {"в XVI–XVII вв.", "in the 16th–17th centuries"}, {"в 16–17 вв.", "в XVI–XVII веках"},
		},
		"names":      {{"v2", "version 2"}, {"version 4.0", "v4"}, {"версия 4.1.0", "v4.1"}, {"GPT-4 scored 80%", "gpt-4 scored 80 percent"}},
		"no numbers": {{"the lake is deep", "the lake is 46 m deep"}, {"", "5"}, {"the lake", "озеро"}},
	} {
		t.Run(name, func(t *testing.T) { checkNumbers(t, false, pairs) })
	}
}

func TestOtherNumbersAreToldApartAcrossFormats(t *testing.T) {
	for name, pairs := range map[string][][2]string{
		"magnitudes": {
			{"1.5 million", "2.5 million"}, {"1500", "1.5 million"}, {"1.5M", "1,5 млрд"}, {"5 млрд", "5 млн"}, {"2k", "20 000"}, {"1.5 million", "15 млн"},
			{"10 000", "1 000"}, {"3,5", "35"}, {"3.5", "3.6"}, {"25 attempts", "5 попыток"}, {"from 900 to 1 million", "900 million"},
			{"a $5-million grant", "a $5-billion grant"}, {"5-million-year-old", "5-billion-year-old"}, {"5-миллионный", "5-тысячный"}, {"EUR300 million", "EUR300 billion"},
			{"release 50 million barrels", "release 50 thousand barrels"}, {"p < .001", "p < .01"}, {"5.97×10²⁴ kg", "5.97×10²² kg"}, {"10⁻⁵ M", "10⁻⁹ M"},
			{"-$5 million", "$5 million"}, {"`-1`", "`1`"}, {"=-1", "=1"},
		},
		"units": {
			{"2 ms", "2 s"}, {"2 км", "2 м"}, {"214 м", "180 metres"}, {"2 GB", "2 MB"}, {"5 лет", "5 месяцев"}, {"20 km/h", "20 m/s"}, {"5 mW", "5 MW"},
			{"-5 °C", "5 °C"}, {"5 m²", "5 m³"}, {"$5 million", "€5 million"}, {"2.5 km", "2,400 m"},
			{"220 kV", "220 V"}, {"100 МПа", "100 кПа"}, {"500 mcg", "500 mg"}, {"50 мегатонн", "50 килотонн"}, {"300 hp", "300 kW"}, {"12 nautical miles", "12 km"},
			{"300 degrees Celsius", "300 degrees Fahrenheit"}, {"78° N", "78° S"}, {"100 Mb/s", "100 MB/s"}, {"3 decades", "3 years"},
			{"$20 per month", "$20 per year"}, {"500 руб. в месяц", "500 руб. в год"}, {"100 requests per minute", "100 requests per hour"},
			{"A$1.2 billion", "US$1.2 billion"}, {"40 patients", "40% of patients"}, {"массой 1500 г.", "массой 1800 г."},
			{"1 TW", "1 GW"}, {"200 ГПа", "200 МПа"}, {"15 ppb", "15 ppm"}, {"5 mSv", "5 Sv"}, {"35‰", "35%"}, {"300 K", "300 °C"}, {"40 Russians", "40% of Russians"},
			{"5 million Australian dollars", "US$5 million"}, {"5 million CHF", "5 million EUR"}, {"$20 per user per month", "$20 per user per year"},
			{"500 руб./мес.", "500 руб./год"}, {"5 cases per million", "5 cases per thousand"}, {"10 mg daily", "10 mg weekly"},
			{"2½ years", "2 years"}, {"at 5 a.m.", "at 5 p.m."}, {"5 часов утра", "5 часов вечера"},
		},
		"percentages": {{"40%", "65%"}, {"40%", "0.65"}, {"5%", "5 percentage points"}, {"5% per year", "5% per month"}, {"5 процентных пунктов", "5 процентов"}},
		"dates": {
			{"in 1911", "in 1927"}, {"in October 1911", "в мае 1911 года"}, {"10 сентября 2024", "17 July 2024"}, {"in the 1990s", "in 2005"},
			{"в XVIII веке", "в 1683 году"}, {"in the 18th century", "in the 19th century"}, {"03/04/2017", "05/06/2017"},
			{"in 753 BC", "in 753 AD"}, {"в 44 г. до н. э.", "в 44 г. н. э."}, {"In March 2018 researchers found water", "In June 2018 researchers found water"}, {"в XVI веке до н. э.", "в XVI веке"}, {"в XV—XVII вв.", "в XVI—XVII вв."}, {"в 2000-х годах", "в 2018 году"}, {"the 2000s", "in 2018"},
		},
		"names": {{"Python 3.10", "Python 3.1"}, {"v2", "v3"}, {"4.0.1", "4.0.2"}, {"OpenSSL 1.0.1g", "OpenSSL 1.0.1f"}, {"GPT-4", "GPT-3"}, {"5G", "4G"}, {"port 7438", "port 5150"}},
	} {
		t.Run(name, func(t *testing.T) { checkNumbers(t, true, pairs) })
	}
}

func TestNumbersInOddTextAreReadWithoutFailing(t *testing.T) {
	for _, s := range []string{"5", "5-", "5 –", "-5", "$", "5$", "5 per", "5 km/", "5 кв", "5 °", "1.2.3.", "2018,", "\xff5\xfe", "5\xc2", "v", "v2.", "99999999999999999999999999", "0.0", "00:00", "5 sq", "Mar", "March", "5 March,", "XX", "век"} {
		readClaim(s)
	}

	// Cut anywhere, in the middle of a letter too.
	for _, s := range []string{
		"Launched v2.0.1 on 3 April 2017 for $5–7 million per user per month, −5 °C, 78° N, p < .05, 5.97×10²⁴ kg, 2½ sq km at 5 p.m., in 44 B.C.",
		"Основан в 988 г. до н. э., в XVI–XVII вв., 90-е годы: 38,4 тыс. человек, 500 руб./мес., 300 л. с., 5 кв. км, 5 п. п., 1 500 г",
	} {
		for i := range len(s) {
			readClaim(s[:i])
			readClaim(s[i:])
			asserted(s[:i], true)
		}
	}
}

func FuzzReadClaim(f *testing.F) {
	f.Add("Company X launched v2.0 on 3 April 2017 for $5–7 million, 40% above 1 500 км²/ч.")
	f.Add("Компания основана в XVIII веке, 38,4 тыс. человек, −5 °C.")

	f.Fuzz(func(t *testing.T, s string) {
		r := readClaim(s)
		if otherFigures(r.figures, r.figures) {
			t.Errorf("%q gives other numbers than itself: %+v", s, r.figures)
		}
	})
}

func TestACountOfAThousandOrTwoIsNotAYear(t *testing.T) {
	for s, want := range map[string]bool{
		"The phone was released in 2007": true, "In 2007 Apple released the phone": true, "in 2007 the phone was released": true, "in 2007, the phone was released": true,
		"The phone was released in 1200 stores": false, "a trial in 1200 patients": false, "On March 12, 1200 people were evacuated": false,
		"Телефон выпущен в 2007": true, "в 2007 году": true, "с 1958 по 2021 год": true, "монета массой 1500 г.": false, "в 1500 случаях": false,
		"В мае 1500 рабочих вышли на улицу": false, "вырос с 1500 до 2000 сотрудников": false,
	} {
		got := false
		for _, f := range readClaim(s).figures {
			got = got || f.date && f.value > 0
		}

		if got != want {
			t.Errorf("%q dated: %v, want %v: %+v", s, got, want, readClaim(s).figures)
		}
	}
}
