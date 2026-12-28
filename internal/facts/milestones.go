package facts

import (
	"slices"
	"strings"
)

// event is the kinds of milestone a word may name, as bits: "launched" may be
// a founding or a release, and names both.
type event uint32

const (
	birth event = 1 << iota
	death
	founding
	opening
	building
	release
	closing
	repair
	crowning
	office
	leaving
	wedding
	graduation
	award
	deal
	flotation
	renaming
	move
	discovery
	enactment
	destruction

	anyEvent = 1<<iota - 1
	starting = founding | opening | building
	ending   = closing | destruction
)

// The milestones that no report of one makes the other. Those a source may
// well confuse - a bank's collapse and its closing, an election won and an
// office taken, a company bought and merged - are left out, for the model.
var unlike = func() map[event]event {
	out := map[event]event{
		birth:     death | crowning | office | leaving | wedding | graduation | award | ending,
		death:     anyEvent &^ (death | ending | leaving | enactment),
		founding:  release | repair | flotation | renaming | crowning | award | ending,
		opening:   repair | renaming | ending,
		building:  repair | renaming | ending,
		release:   ending,
		discovery: ending,
		crowning:  wedding | leaving,
		office:    leaving,
		flotation: closing,
	}

	for a, others := range out {
		for b := event(1); b < anyEvent; b <<= 1 {
			if others&b != 0 {
				out[b] |= a
			}
		}
	}

	return out
}()

// unlikeAll says whether whatever e names is unlike whatever o does.
func (e event) unlikeAll(o event) bool {
	for a := event(1); a < anyEvent; a <<= 1 {
		if e&a != 0 && unlike[a]&o != o {
			return false
		}
	}

	return true
}

// before is where in a life each comes, as far as that is sure: what comes
// first in it is not dated after what comes later.
func (e event) before(o event) bool {
	place := func(e event) int {
		switch {
		case e&birth != 0:
			return 0
		case e&starting != 0:
			return 1
		case e&^(death|ending) == 0:
			return 4
		case e&^(leaving|repair|renaming|flotation) == 0:
			return 3
		}

		return 2
	}

	return place(e) < place(o)
}

var milestoneWords = func() map[string]event {
	out := map[string]event{}

	for e, words := range map[event]string{
		birth: `born birth birthday
			родился родилась родились рожден рождена рождены рождение рождения`,
		death: `died dies death killed killing murder murdered assassinated assassination perished
			умер умерла умерли скончался скончалась кончина погиб погибла погибли гибель убит убита убийство смерть смерти казнен казнена казнь`,
		founding: `founded founding founder founders cofounder cofounded established incorporated inception
			основан основана основано основаны основал основала основали основание основания основатель основателя основателем
			учрежден учреждена учреждено учреждены учредил учредила учредили`,
		founding | opening | building | release | discovery: `created creation creates formed
			создан создана создано созданы создал создала создали создание создания
			образован образована образовано образованы сформирован сформирована сформировано сформированы`,
		founding | opening | release: `launched launches launch
			запущен запущена запущено запущены запустил запустила запустили запуск запуска`,
		founding | opening | building: `opened opens opening built builds constructed construction erected
			построен построена построено построены построил построила построили строительство строительства
			возведен возведена возведено возведены сооружен сооружена сооружено сооружены заложен заложена заложено`,
		founding | opening | building | discovery: `открыт открыта открыто открыты открыл открыла открыли
			открылся открылась открылось открылись открытие открытия`,
		opening | office | crowning: `inaugurated inauguration`,
		opening | repair:            `reopened reopening`,
		release: `released releases release published publishes publication unveiled premiered shipped
			выпущен выпущена выпущено выпущены выпустил выпустила выпустили выпуск релиз релиза
			опубликован опубликована опубликовано опубликованы опубликовал опубликовала издан издана издано изданы
			представлен представлена представлено представил представила представили анонсирован анонсирована`,
		release | leaving | wedding | flotation | opening: `вышел вышла вышло вышли выход выхода`,
		closing: `closed closes closing closure dissolved disbanded discontinued ceased abolished defunct repealed shuttered
			закрыт закрыта закрыто закрыты закрыл закрыла закрыли закрылся закрылась закрылось закрылись закрытие закрытия
			прекращен прекращена прекращено прекращены прекратил прекратила прекратили прекратило прекращение
			ликвидирован ликвидирована ликвидировано упразднен упразднена упразднено расформирован расформирована`,
		repair: `rebuilt renovated renovation reconstructed reconstruction restored restoration refurbished
			реконструирован реконструирована реконструировано реконструкция реконструкции
			отреставрирован отреставрирована реставрация реставрации отремонтирован отремонтирована
			перестроен перестроена восстановлен восстановлена восстановлено`,
		crowning: `crowned coronation enthroned
			коронован коронована короновался короновалась коронация коронации`,
		crowning | office | founding | enactment: `proclaimed declared провозглашен провозглашена провозглашено провозгласил`,
		office: `appointed elected reelected
			назначен назначена избран избрана возглавил возглавила`,
		office | enactment | wedding | crowning: `вступил вступила вступило`,
		leaving:                                 `resigned retired abdicated ousted отрекся отреклась уволен уволена отставка отставки отставку`,
		wedding:                                 `married wed wedding marriage женился замуж свадьба брак`,
		graduation:                              `graduated graduation graduates окончил окончила`,
		award:                                   `won awarded награжден награждена награждено удостоен удостоена лауреатом победил победила выиграл выиграла`,
		deal: `acquired acquisition bought purchased merged merger sold
			приобрел приобрела приобретен приобретена куплен куплена купил купила продан продана продал продала поглощен поглощена`,
		flotation: `ipo`,
		renaming:  `renamed rebranded переименован переименована переименовано переименовали`,
		move:      `moved relocated переехал переехала переехали перенесен перенесена перенесено переведен переведена`,
		discovery: `discovered discovery invented patented
			изобрел изобрела изобретен изобретена изобретено запатентован запатентована обнаружен обнаружена`,
		enactment: `signed ratified adopted enacted approved
			подписан подписана подписано подписал подписали ратифицирован ратифицирована принят принята принято приняты
			утвержден утверждена утверждено`,
		destruction: `destroyed demolished collapsed burned burnt
			разрушен разрушена разрушено снесен снесена снесено сгорел сгорела сгорело рухнул рухнула обрушился обрушилась`,
		death | enactment | deal | starting | release: `executed execution`,
		founding | release:                            `debuted debut`,
		anyEvent &^ (birth | death):                   `became become becomes стал стала стало стали`,
		anyEvent: `began begun begins started starts start happened occurred took appeared emerged
			introduced completed finished held set
			начал начала начали начался началась началось появился появилась появилось появились
			возник возникла возникло состоялся состоялась состоялось произошел произошла произошло завершен завершена завершено`,
	} {
		for _, w := range strings.Fields(words) {
			out[w] = e
		}
	}

	return out
}()

// What says of a launch that it is of a release: "launched v2", "the first
// product was launched".
var (
	releasedThings = set(`version versions update edition beta model product feature
	версия версию версии обновление обновления редакция редакцию модель продукт бета`)
	launchWords = set(`the a an its their his her new first second third next was were is been officially
	свою свой новую новый первую первый вторую второй третью третий была был было`)
)

// Nouns that say who somebody is, not what happened when: "co-founder Jobs left
// in 1985".
var roles = set("founder founders cofounder birthday основатель основателя основателем")

// What says that a thing goes on, which a claim of its end denies.
var ongoing = set("still remains remain today currently now alive continues active сейчас сегодня ныне сих прежнему остается остаются действует работает")

var bounds = set("until till since до момента")

// What a date's own verb may be when the lexicon has no such word.
var (
	joining   = set("and or but then who which that when where after before while и или но а затем который которая которое когда где после")
	pastVerbs = set(`left went lost came ran fell rose grew saw made got gave met beat led kept sent spent joined sank shut split broke quit hit flew
	fought wrote drew withdrew struck fled stood took cut paid put spoke stole swore taught threw chose drove froze sang shot slept`)
)

// verblike says whether a word looks like a verb in the past.
func verblike(w string) bool {
	if pastVerbs[w] || len(w) > 4 && strings.HasSuffix(w, "ed") {
		return true
	}

	for _, ending := range []string{"л", "ла", "ло", "ли", "лся", "лась", "лось", "лись"} {
		if len(w) > len(ending)+4 && strings.HasSuffix(w, ending) {
			return true
		}
	}

	return false
}

var milestonePhrases = map[string]event{
	"declared dead": death, "came out": release, "passed away": death, "shut down": closing, "stepped down": leaving, "went public": flotation, "took office": office,
}

// What a date set off by commas stands with: "In October 2018, ...".
var dateWords = set(`in on by since from until to of the early late mid around about circa year
	в с по до к от на год году года г около`)

// milestone is a date a claim gives and the event it is of.
type milestone struct {
	what event
	when figure
}

// reading is what code can tell of a claim without a model.
type reading struct {
	figures []figure
	negated bool
	// It counts or measures something, dates aside, or says that a thing goes on.
	amounts, ongoing bool
	// Every milestone the claim names, and its dates with theirs: none when
	// what some date is of cannot be told.
	named event
	dated []milestone
}

func readClaim(text string) reading {
	pieces := piecesOf(text)
	r := reading{negated: hasNegation(text)}
	events, clause := make([]event, len(pieces)), make([]int, len(pieces))

	for i, p := range pieces {
		if i > 0 {
			clause[i] = clause[i-1]
		}

		switch {
		case p.pause:
			clause[i]++
		case p.figure != nil:
			r.figures = append(r.figures, *p.figure)
			r.amounts = r.amounts || p.figure.amount()
		default:
			events[i] = eventAt(pieces, i)
			r.named |= events[i]
			r.ongoing = r.ongoing || ongoing[p.word] || (events[i] != 0 && lasting(pieces, i))
		}
	}

	for i, p := range pieces {
		if p.figure == nil || !p.figure.date {
			continue
		}

		what := eventOf(pieces, events, clause, i)
		if what == 0 {
			r.dated = nil
			break
		}

		r.dated = append(r.dated, milestone{what, *p.figure})
	}

	return r
}

// lasting says whether the milestone at i is where something else began or
// ended: "owned it until his death".
func lasting(pieces []piece, i int) bool {
	for j := i - 1; j >= 0 && j >= i-3 && !pieces[j].pause; j-- {
		if bounds[pieces[j].word] {
			return true
		}
	}

	return false
}

// eventOf is what the date at i is of: the last milestone named before it, or
// the first after a date that opens the clause. 0 when it may be of a verb not
// known here. A date on its own - "In 1911, ..." - opens the claim; one further
// on, as in "Lincoln (February 12, 1809 – ...)", is of nothing said.
func eventOf(pieces []piece, events []event, clause []int, i int) event {
	alone := clause[i] == 0

	for j, q := range pieces {
		if clause[j] != clause[i] {
			continue
		}

		alone = alone && (q.word == "" || dateWords[q.word])

		if events[j] == 0 && verblike(q.word) {
			return 0
		}
	}

	at := -1

	for j, e := range events {
		if e != 0 && !roles[pieces[j].word] && (alone || clause[j] == clause[i]) && (j < i || at < 0) {
			at = j
		}
	}

	if at < 0 {
		return 0
	}

	for j := min(at, i) + 1; j < max(at, i); j++ {
		if events[j] == 0 && joining[pieces[j].word] {
			return 0
		}
	}

	return events[at]
}

func eventAt(pieces []piece, i int) event {
	wordAt := func(j int) string {
		if j < 0 || j >= len(pieces) {
			return ""
		}

		return pieces[j].word
	}

	word, before, next := pieces[i].word, wordAt(i-1), wordAt(i+1)

	if e := milestonePhrases[word+" "+next]; e != 0 {
		return e
	}

	e := milestoneWords[word]

	switch {
	case next == "на" && wordAt(i+2) == "свет":
		return birth
	// "re-established".
	case e != 0 && before == "re":
		return anyEvent
	// A paper first published is a paper founded.
	case e == release && (before == "first" || before == "впервые"):
		return release | founding
	// "основан на" is "based on".
	case e == founding && next == "на" && strings.HasPrefix(word, "основан"):
		return 0
	case e == founding|opening|release:
		released := func(step int) bool {
			j := i + step
			for j >= 0 && j < len(pieces) && launchWords[pieces[j].word] {
				j += step
			}

			if j < 0 || j >= len(pieces) {
				return false
			}

			f := pieces[j].figure

			// "4chan launched" is a founding for all its digit.
			return releasedThings[pieces[j].word] || versionWords[pieces[j].word] || f != nil && f.version
		}

		if released(1) || released(-1) {
			return release
		}
	}

	return e
}

// apart says whether two claims do no more than date different milestones, so
// that neither denies the other: a founding in 2018, a release in 2023. In
// doubt they are not: a contradiction passed over is lost, a pair asked about
// costs a question.
func (r reading) apart(o reading) bool {
	if len(r.dated) == 0 || len(o.dated) == 0 || r.amounts || o.amounts || r.negated || o.negated || r.ongoing || o.ongoing ||
		!r.named.unlikeAll(o.named) {
		return false
	}

	return !slices.ContainsFunc(r.dated, func(x milestone) bool {
		return slices.ContainsFunc(o.dated, func(y milestone) bool { return x.tooLateFor(y) || y.tooLateFor(x) })
	})
}

// tooLateFor says whether m, which comes before o in any life, is dated after it.
func (m milestone) tooLateFor(o milestone) bool {
	return m.what.before(o.what) && m.when.after(o.when)
}

func (f figure) after(g figure) bool {
	switch {
	case f.value == 0 || g.value == 0:
		return false
	case f.value != g.value || f.until != g.until:
		return f.value > g.until
	case f.month != g.month:
		return f.month > g.month && g.month != 0
	}

	return f.day > g.day && g.day != 0
}
