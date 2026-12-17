package model

import (
	"bytes"
	"reflect"
	"testing"
)

// Every field of a row, an effect and an input is encoded. The checker tells states apart by
// their encoding, and the journal writes inputs with it, so a field it missed would merge
// states that differ, or lose part of an input on replay.
func TestEncodeCoversEveryField(t *testing.T) {
	encoders := []any{(*Enc).Thread, (*Enc).Part, (*Enc).Delivery, (*Enc).Turn, (*Enc).Proc, (*Enc).Client,
		(*Enc).Spawn, (*Enc).Instance, (*Enc).Project, (*Enc).Item, (*Enc).Request,
		(*Enc).Effect, (*Enc).Input}
	for _, f := range encoders {
		fn := reflect.ValueOf(f)
		typ := fn.Type().In(1)
		encode := func(v reflect.Value) []byte {
			var e Enc
			fn.Call([]reflect.Value{reflect.ValueOf(&e), v})
			return e.B
		}
		zero := encode(reflect.New(typ).Elem())
		for _, path := range leaves(typ, nil) {
			v := reflect.New(typ).Elem()
			setNonZero(v.FieldByIndex(path))
			if bytes.Equal(encode(v), zero) {
				t.Errorf("%s.%s isn't encoded", typ.Name(), typ.FieldByIndex(path).Name)
			}
		}
	}
}

// leaves lists the paths to typ's fields, through nested structs.
func leaves(typ reflect.Type, prefix []int) [][]int {
	var out [][]int
	for i := range typ.NumField() {
		path := append(append([]int(nil), prefix...), i)
		if f := typ.Field(i); f.Type.Kind() == reflect.Struct {
			out = append(out, leaves(f.Type, path)...)
		} else {
			out = append(out, path)
		}
	}
	return out
}

func setNonZero(v reflect.Value) {
	switch v.Kind() {
	case reflect.Bool:
		v.SetBool(true)
	case reflect.Int, reflect.Int64:
		v.SetInt(1)
	case reflect.Uint8:
		v.SetUint(1)
	case reflect.String:
		v.SetString("x")
	case reflect.Struct:
		for i := range v.NumField() {
			setNonZero(v.Field(i))
		}
	case reflect.Slice:
		s := reflect.MakeSlice(v.Type(), 1, 1)
		setNonZero(s.Index(0))
		v.Set(s)
	default:
		panic("unhandled kind " + v.Kind().String())
	}
}
