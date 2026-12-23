package harness

import "testing"

func TestPolarityInOrdinaryProse(t *testing.T) {
	borneOut := [][2]string{
		{"Go does not have exceptions; functions return errors as ordinary values.", "Go functions return errors as ordinary values."},
		{"Go does not have exceptions; functions return errors as ordinary values.", "Go has no exceptions."},
		{"No significant difference in mortality was observed between the two groups.", "Mortality did not differ significantly between the two groups."},
		{"Without treatment, the infection resolves within two weeks in most patients.", "The infection resolves within two weeks in most patients without treatment."},
		{"The model was trained for 90 epochs without data augmentation and reached 76.1% accuracy.", "The model reached 76.1% accuracy after 90 epochs."},
		{"Unlike MySQL, PostgreSQL does not support unsigned integers.", "PostgreSQL does not support unsigned integers."},
		{"The bill passed the Senate but has not yet been signed by the president.", "The bill passed the Senate."},
		{"The bill passed the Senate but has not yet been signed by the president.", "The bill has not been signed by the president."},
		{"Sleep deprivation impaired recall, though it did not affect recognition memory.", "Sleep deprivation did not affect recognition memory."},
		{"Sleep deprivation impaired recall, though it did not affect recognition memory.", "Sleep deprivation impaired recall."},
		{"Containers share the host kernel and do not need a separate operating system.", "Containers share the host kernel."},
		{"Containers share the host kernel and do not need a separate operating system.", "Containers do not need a separate operating system."},
		{"The company did not disclose the price but said the deal would close in March.", "The company said the deal would close in March."},
		{"Requests that do not include a valid token are rejected with status 401.", "Requests without a valid token are rejected with status 401."},
		{"Requests that do not include a valid token are rejected with status 401.", "Requests that do not include a valid token are rejected."},
		{"If no index exists, the planner falls back to a sequential scan.", "The planner falls back to a sequential scan when no index exists."},
		{"Neither drug reduced blood pressure.", "The drugs did not reduce blood pressure."},
		{"Aspirin reduced mortality by 12% (95% CI 8-16) and there was no increase in bleeding.", "Aspirin reduced mortality by 12%."},
		{"Aspirin reduced mortality by 12% (95% CI 8-16) and there was no increase in bleeding.", "Aspirin caused no increase in bleeding."},
		{"The service is free for up to 1000 requests; no credit card is required.", "The service is free for up to 1000 requests."},
		{"Memory safety is guaranteed without a garbage collector.", "Memory safety is guaranteed without a garbage collector."},
		{"В отличие от MySQL, PostgreSQL не поддерживает беззнаковые числа.", "PostgreSQL не поддерживает беззнаковые числа."},
		{"Препарат снизил смертность на 12 процентов и не увеличил частоту кровотечений.", "Препарат снизил смертность на 12 процентов."},
		{"Препарат снизил смертность на 12 процентов и не увеличил частоту кровотечений.", "Препарат не увеличил частоту кровотечений."},
		{"Закон приняли, но президент его ещё не подписал.", "Закон приняли."},
		{"Без лечения инфекция проходит за две недели.", "Без лечения инфекция проходит за две недели."},
		{"Сервис бесплатен до 1000 запросов, карта не нужна.", "Сервис бесплатен до 1000 запросов."},
		{"Контейнеры используют ядро хоста и не требуют отдельной операционной системы.", "Контейнерам не требуется отдельная операционная система."},
		{"Значимых различий между группами не обнаружено.", "Между группами не обнаружено значимых различий."},
		{"Ни один из препаратов не снизил давление.", "Препараты не снизили давление."},
		{"Мост не ремонтировали с 1986 года, поэтому движение по нему закрыли.", "Движение по мосту закрыли."},
	}
	denied := [][2]string{
		{"Go does not have exceptions; functions return errors as ordinary values.", "Go has exceptions."},
		{"No significant difference in mortality was observed between the two groups.", "A significant difference in mortality was observed between the two groups."},
		{"Unlike MySQL, PostgreSQL does not support unsigned integers.", "PostgreSQL supports unsigned integers."},
		{"The bill passed the Senate but has not yet been signed by the president.", "The bill has been signed by the president."},
		{"The bill passed the Senate but has not yet been signed by the president.", "The bill has not passed the Senate."},
		{"Sleep deprivation impaired recall, though it did not affect recognition memory.", "Sleep deprivation affected recognition memory."},
		{"Containers share the host kernel and do not need a separate operating system.", "Containers need a separate operating system."},
		{"Aspirin reduced mortality by 12% (95% CI 8-16) and there was no increase in bleeding.", "Aspirin did not reduce mortality by 12%."},
		{"Neither drug reduced blood pressure.", "The drug reduced blood pressure."},
		{"Препарат снизил смертность на 12 процентов и не увеличил частоту кровотечений.", "Препарат увеличил частоту кровотечений."},
		{"Препарат снизил смертность на 12 процентов и не увеличил частоту кровотечений.", "Препарат не снизил смертность на 12 процентов."},
		{"Значимых различий между группами не обнаружено.", "Между группами обнаружено значимое различие."},
		{"Ни один из препаратов не снизил давление.", "Один из препаратов снизил давление."},
		{"Сервис бесплатен до 1000 запросов, карта не нужна.", "Для сервиса нужна карта."},
	}

	for _, c := range borneOut {
		if otherPolarity(c[1], c[0]) {
			t.Errorf("rejected %q on %q", c[1], c[0])
		}
	}
	for _, c := range denied {
		if !otherPolarity(c[1], c[0]) {
			t.Errorf("accepted %q on %q", c[1], c[0])
		}
	}
}
