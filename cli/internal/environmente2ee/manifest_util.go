package environmente2ee

func clearValues(values map[string][]byte) {
	for _, value := range values {
		clear(value)
	}
}
