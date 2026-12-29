//go:build !darwin

package view

import "github.com/egoist/mygo"

func islandNotch(*mygo.Window) mygo.Rectangle { return mygo.Rectangle{} }
