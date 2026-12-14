//go:build ignore

package main

import (
	"fmt"
	"reflect"

	utls "github.com/refraction-networking/utls"
)

func extID(ext utls.TLSExtension) any {
	if e, ok := ext.(interface{ ExtensionId() uint16 }); ok {
		return e.ExtensionId()
	}
	v := reflect.ValueOf(ext)
	if v.Kind() == reflect.Pointer && !v.IsNil() {
		v = v.Elem()
	}
	if v.Kind() == reflect.Struct {
		if f := v.FieldByName("Id"); f.IsValid() {
			return f.Interface()
		}
	}
	return "?"
}

func main() {
	spec, err := utls.UTLSIdToSpec(utls.HelloChrome_131)
	if err != nil {
		panic(err)
	}
	t := reflect.TypeOf(spec)
	for i := 0; i < t.NumField(); i++ {
		fmt.Printf("field %s %s\n", t.Field(i).Name, t.Field(i).Type)
	}
	fmt.Printf("ciphers=%v\n", spec.CipherSuites)
	for i, ext := range spec.Extensions {
		fmt.Printf("  [%d] %T id=%v\n", i, ext, extID(ext))
	}
}
