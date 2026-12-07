package wire

import (
	"fmt"
	"strconv"
)

// listItems reads a list value. An absent or null list is empty. It records a value that
// is not a list and reports whether the value was a list.
func listItems(errors *fieldErrors, location string, value Value, found bool) ([]Value, bool) {
	if !found || value.Kind == Null {
		return nil, true
	}
	if value.Kind != Array {
		errors.add(location, problem("Input should be a valid list", "list_type"))
		return nil, false
	}
	return value.Items, true
}

// checkListLength records a list with fewer than minimum or more than maximum items, in
// pydantic's words, and reports whether the length is valid.
func checkListLength(errors *fieldErrors, location string, length, minimum, maximum int) bool {
	if length < minimum {
		errors.add(location, problem(fmt.Sprintf("List should have at least %d %s after validation, not %d", minimum, items(minimum), length), "too_short"))
		return false
	}
	if length > maximum {
		errors.add(location, problem(fmt.Sprintf("List should have at most %d %s after validation, not %d", maximum, items(maximum), length), "too_long"))
		return false
	}
	return true
}

// items picks the singular or plural noun for a list length message.
func items(count int) string {
	if count == 1 {
		return "item"
	}
	return "items"
}

// textListField is an optional list of strings, empty when absent or null. Each item
// goes through rule.
type textListField struct {
	key     string
	target  *[]string
	maximum int
	rule    textRule
}

func (field *textListField) name() string { return field.key }

func (field *textListField) read(errors *fieldErrors, location string, value Value, found bool) bool {
	values, ok := listItems(errors, location, value, found)
	texts := make([]string, 0, len(values))
	for index, item := range values {
		text, err := CoerceString(item)
		errors.add(location+"."+strconv.Itoa(index), err)
		ok = ok && err == nil
		texts = append(texts, text)
	}
	*field.target = texts
	return ok
}

func (field *textListField) check(errors *fieldErrors, location string) {
	texts := *field.target
	if !checkListLength(errors, location, len(texts), 0, field.maximum) {
		return
	}
	for index := range texts {
		field.rule(errors, location+"."+strconv.Itoa(index), &texts[index])
	}
}

func (field *textListField) encode() Value { return TextList(*field.target) }

// intListField is an optional list of strict integers in limits, empty when absent or
// null. Encoding leaves an empty list out, so an additive field keeps the encoding of
// older requests.
type intListField struct {
	key     string
	target  *[]int64
	maximum int
	limits  IntRange
}

func (field *intListField) name() string { return field.key }

func (field *intListField) read(errors *fieldErrors, location string, value Value, found bool) bool {
	values, ok := listItems(errors, location, value, found)
	numbers := make([]int64, 0, len(values))
	for index, item := range values {
		number, err := CoerceStrictInt(item, field.limits)
		errors.add(location+"."+strconv.Itoa(index), err)
		ok = ok && err == nil
		numbers = append(numbers, number)
	}
	*field.target = numbers
	return ok
}

func (field *intListField) check(errors *fieldErrors, location string) {
	numbers := *field.target
	if !checkListLength(errors, location, len(numbers), 0, field.maximum) {
		return
	}
	for index, number := range numbers {
		errors.add(location+"."+strconv.Itoa(index), checkInt64Range(number, field.limits))
	}
}

func (field *intListField) encode() Value {
	values := make([]Value, 0, len(*field.target))
	for _, number := range *field.target {
		values = append(values, IntValue(number))
	}
	return ListValue(values)
}

func (field *intListField) omit() bool { return len(*field.target) == 0 }

// objectListField is a required list of objects of one shape. fields binds the fields of
// one item, and rule, when set, checks the rules that span the fields of one item.
type objectListField[Item any] struct {
	key     string
	target  *[]Item
	minimum int
	maximum int
	fields  func(item *Item) []fieldSpec
	rule    func(item *Item) string
}

func (field *objectListField[Item]) name() string { return field.key }

func (field *objectListField[Item]) read(errors *fieldErrors, location string, value Value, found bool) bool {
	if !found {
		missingField(errors, location)
		return false
	}
	values, ok := listItems(errors, location, value, true)
	before := len(errors.fields)
	list := make([]Item, len(values))
	for index, item := range values {
		itemLocation := location + "." + strconv.Itoa(index)
		if item.Kind != Object {
			errors.add(itemLocation, problem("Input should be a valid dictionary or instance of an object", "model_type"))
			continue
		}
		readObject(errors, itemLocation, item, field.fields(&list[index]))
	}
	*field.target = list
	return ok && len(errors.fields) == before
}

func (field *objectListField[Item]) check(errors *fieldErrors, location string) {
	list := *field.target
	if !checkListLength(errors, location, len(list), field.minimum, field.maximum) {
		return
	}
	for index := range list {
		itemLocation := location + "." + strconv.Itoa(index)
		before := len(errors.fields)
		checkFields(errors, itemLocation, field.fields(&list[index]))
		if field.rule == nil || len(errors.fields) != before {
			continue
		}
		if message := field.rule(&list[index]); message != "" {
			errors.add(itemLocation, valueError(message))
		}
	}
}

func (field *objectListField[Item]) encode() Value {
	values := make([]Value, 0, len(*field.target))
	for index := range *field.target {
		values = append(values, encodeFields(field.fields(&(*field.target)[index])))
	}
	return ListValue(values)
}
