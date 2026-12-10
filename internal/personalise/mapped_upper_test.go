package personalise

import "testing"

// The plank family's no-heart files draw a name exactly as it arrives, and the
// Go plank path always upper-cased it. A registry product mapping its names as
// 'upper' must print RAHUL for "Rahul", quoted like any text.
func TestUpperWritesTheNameInCapitals(t *testing.T) {
	args, err := MappedArgs(
		lineProps("STEP 4-First Name-", "Rahul", "STEP 5-Second Name", "priya"),
		[]FieldMap{
			{PropertyKey: "step 4 first name", ScadVariable: "NAME_L", Kind: KindFor("upper")},
			{PropertyKey: "step 5 second name", ScadVariable: "NAME_R"},
		},
	)
	if err != nil {
		t.Fatalf("mapped args: %v", err)
	}
	if args["NAME_L"] != `"RAHUL"` {
		t.Errorf("NAME_L = %s, want \"RAHUL\"", args["NAME_L"])
	}
	// A plain string row is untouched: only 'upper' changes the case.
	if args["NAME_R"] != `"priya"` {
		t.Errorf("NAME_R = %s, want \"priya\"", args["NAME_R"])
	}
}

func TestUpperIsTextNotANumber(t *testing.T) {
	if !ValueUpper.IsText() || ValueUpper.Unquoted() {
		t.Fatal("upper must be quoted text")
	}
	if ValueCount.IsText() || ValueNumber.IsText() {
		t.Fatal("count and number are not text")
	}
}

func TestUpperAnnotation(t *testing.T) {
	src := "NAME_L = \"\"; // @from STEP 4-First Name- @upper @max 12\n"
	a := AnnotatedParams([]byte(src))["NAME_L"]
	if a.Kind != ValueUpper || !a.KindStated {
		t.Fatalf("got kind %q stated=%v", a.Kind, a.KindStated)
	}
}

// A name longer than the field fits is refused before OpenSCAD runs, with a
// sentence naming the value, the limit and the field.
func TestMaxRunesRefusesALongName(t *testing.T) {
	maps := []FieldMap{{PropertyKey: "step 4 first name", ScadVariable: "name1", MaxRunes: 12}}
	_, err := MappedArgs(lineProps("STEP 4-First Name-", "VENKATARAMANAN"), maps)
	if err == nil || err.Error() != `"VENKATARAMANAN" is 14 characters; at most 12 fit in step 4 first name` {
		t.Fatalf("got %v", err)
	}
	if _, err := MappedArgs(lineProps("STEP 4-First Name-", "LAKSHMINARAY"), maps); err != nil {
		t.Fatalf("twelve letters refused: %v", err)
	}
}
