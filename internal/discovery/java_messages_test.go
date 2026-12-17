package discovery

import (
	"strings"
	"testing"
)

const messageEnum = `package example;
import example.readers.Incoming;
class Bus {
 enum Kind {
   SUBMIT(0x0A, Side.REQUEST, Incoming.codec),
   ACK(11, Side.RESPONSE, Ack.writer);
   final int opcode;
   final Side direction;
   final Codec<?> codec;
 }
}`

func TestJavaMessageDefinitions(t *testing.T) {
	var j javaMessages
	j.observe("app", "Bus.java", messageEnum)
	j.observe("app", "readers/Incoming.java", `package example.readers;
class Incoming {
  class Nested { static Codec codec = ignored; }
  static final Codec<Incoming> codec = create();
}`)
	j.observe("app", "Ack.java", `package example; class Ack { static final EncoderCodec writer = build(); }`)
	j.observe("other", "Ack.java", `package example; class Ack { static final EncoderCodec writer = build(); }`)
	rows := j.resolve()
	if len(rows) != 2 || rows[0].Message.Definition != "readers/Incoming.java:4" || rows[0].Message.Opcode != 10 ||
		rows[0].Message.Direction != "REQUEST" || rows[1].Message.Definition != "Ack.java:1" || rows[1].Message.Codec != "Ack.writer" {
		t.Fatal(rows)
	}
	j.observe("app", "extra/Ack.java", `package example; class Ack { static final EncoderCodec writer = build(); }`)
	if j.resolve()[1].Message.Definition != "" {
		t.Fatal("linked ambiguous codec")
	}
}

func TestJavaMessageTableRejectsGuesswork(t *testing.T) {
	for _, raw := range []string{
		"/* " + messageEnum + " */",
		strings.Replace(messageEnum, "0x0A", "11", 1),
		strings.Replace(messageEnum, "0x0A", "next()", 1),
		strings.Replace(messageEnum, "Side.REQUEST", "Side.OTHER", 1) + " // REQUEST",
		strings.Replace(messageEnum, "final int opcode;", "", 1) + " // opcode",
		strings.Replace(messageEnum, "Incoming.codec", "create()", 1),
		strings.Replace(messageEnum, "Incoming.codec", `"Incoming.codec"`, 1),
	} {
		var j javaMessages
		j.observe("app", "Bus.java", raw)
		if rows := j.resolve(); len(rows) > 0 {
			t.Fatalf("unexpected %v", rows)
		}
	}
}

func FuzzJavaMessageDeclarations(f *testing.F) {
	f.Add(messageEnum)
	f.Add("enum Kind { ACK(0, Side.RESPONSE, Ack.writer); int opcode; Side direction; Codec codec; }")
	f.Fuzz(func(t *testing.T, src string) {
		if len(src) > 32768 {
			t.Skip()
		}
		var j javaMessages
		j.observe("app", "Bus.java", "// enum REQUEST RESPONSE codec opcode\n"+src)
		for _, row := range j.resolve() {
			if row.Service != "app" || row.Message.Opcode < 0 || !javaIdentifier.MatchString(row.Message.Name) ||
				(row.Message.Direction != "REQUEST" && row.Message.Direction != "RESPONSE") {
				t.Fatal(row)
			}
		}
	})
}
