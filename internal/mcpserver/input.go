package mcpserver

import "github.com/google/jsonschema-go/jsonschema"

// constraint narrows a tool's input beyond what its Go type says.
type constraint func(*jsonschema.Schema)

// input is the schema of In under the constraints. The model reads it, and the
// SDK refuses arguments outside it before the tool runs, naming what is
// allowed.
func input[In any](constraints ...constraint) *jsonschema.Schema {
	s, err := jsonschema.For[In](nil)
	if err != nil {
		panic(err)
	}
	for _, narrow := range constraints {
		narrow(s)
	}
	return s
}

// oneOf holds a property, or each item of a list, to the given values.
func oneOf(property string, values ...string) constraint {
	return func(s *jsonschema.Schema) {
		p := s.Properties[property]
		if p.Items != nil {
			p = p.Items
		}
		for _, v := range values {
			p.Enum = append(p.Enum, v)
		}
	}
}

func between(property string, low, high float64) constraint {
	return func(s *jsonschema.Schema) {
		p := s.Properties[property]
		p.Minimum, p.Maximum = &low, &high
	}
}
