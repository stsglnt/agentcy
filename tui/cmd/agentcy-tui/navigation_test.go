package main

import (
	"testing"
)

// zoneWithID returns the zone with id on screen and whether it exists.
func zoneWithID(m model, id string) (zone, bool) {
	for _, item := range m.zones() {
		if item.id == id {
			return item, true
		}
	}
	return zone{}, false
}

func TestCtrlWOpensTheWorkplacesWhileTypingAndComesBack(t *testing.T) {
	fake, _, _ := workplacesFake(t)
	m := sized(chatModel(t, fake), 140, 30)
	m = typeText(t, m, "draft")

	m = pressDriven(t, m, "ctrl+w")
	if m.screen != screenWorkplaces || len(m.workplaces.items) != 2 {
		t.Fatalf("screen %v with %d workplaces, want the workplace screen", m.screen, len(m.workplaces.items))
	}

	m = pressDriven(t, m, "ctrl+w")
	if m.screen != screenChat || m.chat.focus != focusInput || m.chat.input.Value() != "draft" {
		t.Fatalf("screen %v focus %v input %q, want the chat with the draft kept", m.screen, m.chat.focus, m.chat.input.Value())
	}
}

func TestCtrlWKeepsTheNewChatFormAndTheCloseDialog(t *testing.T) {
	fake, _, _ := workplacesFake(t)
	m := sized(chatModel(t, fake), 140, 30)

	closing := pressDriven(t, m, "ctrl+x")
	if closing = pressDriven(t, closing, "ctrl+w"); closing.screen != screenChat || !closing.chat.closing {
		t.Fatalf("screen %v closing %v, want the close dialog kept", closing.screen, closing.chat.closing)
	}

	form := pressDriven(t, sized(newModel(fake, "/work"), 140, 30), "n")
	if form = pressDriven(t, form, "ctrl+w"); form.screen != screenNew {
		t.Fatalf("screen %v, want the new chat form kept", form.screen)
	}
}

func TestTheBreadcrumbOpensTheWorkplaces(t *testing.T) {
	fake, _, _ := workplacesFake(t)
	m := sized(chatModel(t, fake), 140, 30)

	crumb, found := zoneWithID(m, "workplaces")
	if !found || crumb.y != 0 {
		t.Fatalf("crumb %+v found %v, want it in the top bar", crumb, found)
	}
	m, command := click(t, m, crumb.x0, crumb.y)
	m = drive(t, m, command)
	if m.screen != screenWorkplaces {
		t.Fatalf("screen %v, want the workplace screen", m.screen)
	}
	if _, found := zoneWithID(m, "workplaces"); found {
		t.Fatal("the breadcrumb stays clickable on the workplace screen")
	}
}

func TestTabSkipsPanelsANarrowTerminalHides(t *testing.T) {
	m := sized(chatModel(t, &fakeOperator{}), 60, 30)

	for _, key := range []string{"tab", "shift+tab", "esc"} {
		m, _ = press(t, m, key)
		if m.chat.focus != focusInput {
			t.Fatalf("%s moved focus to %v, a panel the terminal hides", key, m.chat.focus)
		}
	}

	wide := sized(m, 90, 30) // the chat list fits, the team panel does not
	if wide, _ = press(t, wide, "tab"); wide.chat.focus != focusList {
		t.Fatalf("tab on a 90-column terminal gave focus %v, want the chat list", wide.chat.focus)
	}
}
