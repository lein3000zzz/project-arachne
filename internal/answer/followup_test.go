package answer

import (
	"strings"
	"testing"
)

func questions(list string) []string {
	var out []string
	for line := range strings.Lines(strings.ReplaceAll(list, "@", "`")) {
		if q := strings.TrimSpace(line); q != "" {
			out = append(out, q)
		}
	}
	return out
}

func TestStandaloneQuestionsAreNotRewritten(t *testing.T) {
	for _, q := range questions(`
		Why does PostgreSQL use MVCC instead of locking?
		Why is the sky blue?
		Why do birds migrate in winter?
		What is the state of battery recycling this year?
		How does the this keyword work in JavaScript?
		How does @this@ binding work in arrow functions?
		Is it possible to run PostgreSQL on ARM?
		Is it safe to take ibuprofen with alcohol?
		How long does it take to climb K2?
		Does Rust guarantee that memory is freed?
		Which databases that support MVCC are fastest?
		How do Kubernetes pods get their IP addresses?
		What is Raft and how does it elect a leader?
		what is raft and how does it elect a leader?
		Do both Raft and Paxos need a majority quorum?
		How do vaccines trigger immunity and why does it fade?
		If a replica dies, does it resync from the leader?
		When PostgreSQL crashes, how does it recover?
		Почему PostgreSQL использует MVCC?
		Почему небо голубое?
		Что такое Raft и как он выбирает лидера?
		Кто такой Наполеон и почему его сослали?
		Как работает WAL в PostgreSQL и зачем он нужен?
		Что известно о том, как мозг хранит память?
		Что-то блокирует vacuum в PostgreSQL?
		Why is it that vaccines need boosters?
		Do Raft and Paxos use the same quorum size?
		Is it true that coffee raises blood pressure?
		What happened to inflation in Russia this year?
		PostgreSQL — это реляционная СУБД?
		Как изменилась инфляция в этом году?
		Are there any downsides to PostgreSQL logical replication?
		What is consensus and how is it reached?
		Does the evidence show that meditation lowers cortisol?
		Если лидер Raft падает, то кто принимает записи?
		what does 'this' refer to in javascript?
		What does "this" mean in Java constructors?
		What does “this” mean in Java constructors?
		How do IT departments manage laptops?
		What does an IT manager do?
		What is IT outsourcing?
		How big is the IT market in India?
		Как устроена IT-компания?
		Сколько зарабатывают в IT в Москве?
		Why is it so hard to cure cancer?
		Why is it called the Dead Sea?
		Why is it dark at night?
		Why is it colder at higher altitudes?
		Why does it rain more in autumn?
		Is it worth learning Haskell in 2026?
		What does it mean to be conscious?
		Does it hurt to get a tattoo?
		От чего умер Пушкин и где он похоронен?
		В чём суть теории струн и почему её критикуют?
		В каком году распался СССР и почему это произошло?
		С какой скоростью летит МКС и почему она не падает?
		Для чего нужен Redis и когда его использовать?
		In what year did the USSR collapse and why did it happen?
		On what principle does radar work and who invented it?
		Which one is faster: quicksort or mergesort?
		Why does this happen: PostgreSQL vacuum never finishes?
		Why do these mushrooms glow: Mycena chlorophos?
		Почему это важно: сон для памяти?
		Что это такое — квантовая запутанность?
		Чем опасен этот гриб: бледная поганка?
		Does Raft use the same quorum as Paxos?
		Why did the First World War start?
		Почему распался Третий рейх?
		Why is Rust faster than Python?
		Почему Rust быстрее Python?
		Did Homo sapiens arrive earlier than 300 thousand years ago?
		Is it hard to learn Japanese kanji?
	`) {
		if NeedsContextualization(q) {
			t.Errorf("rewritten: %s", q)
		}
	}
}

func TestFollowUpsAreRewritten(t *testing.T) {
	for _, q := range questions(`
		How fast is it under load?
		What are the main disadvantages of it?
		How does PostgreSQL compare to it?
		When did Einstein publish it?
		For large files, how does it perform?
		In production, does it scale?
		Thanks, how does it work?
		Why so slow?
		Why is that?
		How do you prove that?
		What does that mean in practice?
		What is the evidence for that claim?
		Does the same apply to MySQL?
		Is it safe?
		Is it possible to scale?
		How long does it take to load?
		What are the limits of their approach?
		Why does this happen?
		How does this algorithm handle partitions?
		Понятно, а что с памятью?
		Как они хранят данные?
		Почему так медленно?
		Кто его убил?
		А после того?
		В чём их отличие?
		Сколько это стоит?
		Какие у него недостатки?
		Как насчёт стоимости лицензии?
		Is Rust faster than it?
		Which one is faster?
		What else should I know?
		Can you explain that?
		Почему это происходит?
		Как работает это в продакшене?
		Когда случилось это?
		Does it support PostgreSQL?
		What did they find about sleep spindles?
		Who else disputes those results?
		Чем он отличается от Kafka?
		Что насчёт этого подхода?
		What happens if it fails?
		what happens when it crashes?
		What happens if this fails?
		What are the risks if I use it daily?
		Are there cases when it fails?
		How many people died because of it?
		What problems arise because of this?
		How do I deploy and monitor it?
		How can I install and configure it?
		What changed after they released it?
		What happened after that?
		What happened before that?
		If I use Docker, does it still work?
		When traffic spikes, does it scale?
		I see. How does it scale?
		Makes sense. How does it handle failures?
		Good answer, how does it scale?
		Wait, why does it need a quorum?
		You mentioned Raft, how does it compare?
		Что произойдёт, если он упадёт?
		Что случится, если его отключить?
		Как установить и настроить его?
		Правда ли, что он умер в бедности?
		Можно ли сказать, что он устарел?
		Верно ли, что она поддерживает JSON?
		Я понял. Как он масштабируется?
		Is it safe to use in production?
		Is it hard to set up in Kubernetes?
		Is it easy to learn for beginners?
		Is it good for large datasets?
		Is it better for write-heavy workloads?
		Is it better to use the second one?
		Is it safe for pregnant women?
		Is it hard to migrate from MySQL?
		Does it make sense for small teams?
		How much does it cost for small teams?
		How long does it take to recover from a crash?
		Does Kubernetes support that natively?
		Why did Google choose that approach?
		Which companies use that approach?
		How many people use that today?
		What year did that happen?
		Isn't that dangerous?
		Didn't that fail in 2019?
		Doesn't that contradict the first source?
		PostgreSQL это поддерживает?
		PostgreSQL это умеет?
		Поддерживает ли PostgreSQL это?
		Как Google это решает?
		Как в MySQL это сделать?
		Do both work on Windows?
		Are both available in Europe?
		Is the latter supported on Windows?
		Does the former support ACID?
		Which one works better with Kubernetes?
		Which one does Google use?
		What else did Google find?
		Tell me more about the Google paper
		Расскажи подробнее про исследование Google
		Does MySQL have the same problem?
		Does MySQL do the same?
		What is wrong with the approach mentioned above?
		When did scientists discover its structure?
		Where can people read their papers?
		What is the reason behind their decision?
		Что с этим делать?
		Как с этим бороться?
		Как этим пользоваться?
		Кто с этим не согласен?
		Как ими управлять?
		В той статье есть цифры?
		Что насчёт памяти?
		Question: how does it scale?
		HOW DOES IT SCALE UNDER LOAD?
		How Does It Work In Practice?
		My server runs Ubuntu 22.04. Will it work?
		My laptop has 8 GB of RAM. Can it run?
		My team uses Windows. Does it support that?
		Мой сервер на Ubuntu 22.04. Он запустится?
		Compared to Kafka, is it faster?
		Unlike Kafka, does it need ZooKeeper?
		Besides Google, who uses it?
		According to Google, how fast is it?
		Кроме Google, кто его использует?
		Согласно Google, насколько он быстрый?
		After a crash, does it lose data?
		Nice answer. Next question: how does it scale?
		Good to know. Last question: is it free?
		Хороший ответ. Следующий вопрос: как он масштабируется?
		Is it safe to take every day?
		Is it safe to use daily?
		Is it safe to eat raw?
		Is it okay to take long term?
		Is it hard to learn quickly?
		Is it possible to recover fully?
		How long does it take to start working?
		How long does it take to take effect?
		How long does it take to see results?
		How long does it take to fully charge?
		How much does it cost to run yearly?
		Is it worth using with Django?
		Is it worth buying in 2026?
		Is it worth learning for beginners?
		То же самое верно для Kafka?
		Верно ли то же самое для MySQL?
		Работает ли то же самое в MySQL?
		Та же проблема есть в MySQL?
		Есть ли та же проблема в MySQL?
		Те же проблемы есть у Kafka?
		Is the previous version faster than PostgreSQL 16?
		Is the previous approach faster than Raft?
		Is the above method better than Raft?
		Is the performance the same as before?
		Did NASA confirm that in 2020?
		Did Apple report that in 2022?
		Who found that in 2019?
		Do studies show that for adults too?
		Did Google claim that in the original paper?
		Can you prove that for prime numbers?
		What happened that year?
		Who won that year?
		What was inflation that year?
		Who was president at that moment?
		What was life like in those years?
		Что произошло в этот день?
		Why is the second option better?
		Why was the first version slower?
		Why is the third step needed?
		Why is Redis faster?
		Why not use Redis instead?
		Почему второй вариант лучше?
		Почему первый способ медленнее?
		Почему Kafka быстрее?
		Почему тогда все используют Kafka?
		Зачем тогда нужен второй сервер?
	`) {
		if !NeedsContextualization(q) {
			t.Errorf("left as it is: %s", q)
		}
	}
}

func TestOddQuestionsDoNotPanic(t *testing.T) {
	for _, q := range []string{"", "?", "—", "`", "``", "`this", "🙂", ": :", "' '", "-", "...", "#x", "и", "то", "что-то", "it to", "if", "because of", "is it to"} {
		NeedsContextualization(q)
	}
}
