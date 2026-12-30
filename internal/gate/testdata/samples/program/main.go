// Command program prints the sum of its arguments.
package main

import (
	"fmt"
	"os"
	"strconv"
)

func main() {
	var prices []int
	for _, arg := range os.Args[1:] {
		price, err := strconv.Atoi(arg)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		prices = append(prices, price)
	}
	fmt.Println(total(prices))
}

// total adds up all prices.
func total(prices []int) int {
	sum := 0
	for _, price := range prices {
		sum += price
	}
	return sum
}
