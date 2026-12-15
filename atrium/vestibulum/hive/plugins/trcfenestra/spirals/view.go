//go:build darwin || linux

// Package spirals renders the Fenestra environment nodes with g3n.
package spirals

import (
	"runtime"
	"time"

	"github.com/g3n/engine/app"
	"github.com/g3n/engine/camera"
	"github.com/g3n/engine/core"
	"github.com/g3n/engine/geometry"
	"github.com/g3n/engine/gls"
	"github.com/g3n/engine/graphic"
	"github.com/g3n/engine/gui"
	"github.com/g3n/engine/light"
	"github.com/g3n/engine/material"
	"github.com/g3n/engine/math32"
	"github.com/g3n/engine/renderer"
	"github.com/g3n/engine/util"
	"github.com/g3n/engine/window"
	"github.com/trimble-oss/tierceron/atrium/vestibulum/hive/plugins/trcfenestra/spirals/data"
)

// Run opens a local two-node g3n view. Run it in the companion executable, not
// in the kernel's or Bubble Tea's event loop.
func Run() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	a := app.App(1200, 800, "Tierceron environments")
	scene := core.NewNode()
	gui.Manager().Set(scene)
	cam := camera.New(1)
	cam.SetPosition(-0.5, 0, 5)
	scene.Add(cam)
	camera.NewOrbitControl(cam)

	resize := func(_ string, _ interface{}) {
		width, height := a.GetFramebufferSize()
		a.Gls().Viewport(0, 0, int32(width), int32(height))
		if height > 0 {
			cam.SetAspect(float32(width) / float32(height))
		}
	}
	a.Subscribe(window.OnWindowSize, resize)
	resize("", nil)
	a.Subscribe(window.OnKeyDown, func(_ string, event interface{}) {
		if event.(*window.KeyEvent).Key == window.KeyEscape {
			a.Exit()
		}
	})

	scene.Add(light.NewAmbient(math32.NewColor("white"), 0.8))
	pointLight := light.NewPoint(math32.NewColor("white"), 5)
	pointLight.SetPosition(1, 0, 3)
	scene.Add(pointLight)
	path := []math32.Vector3{}
	for n := -1.9; n < -0.1; n += 0.1 {
		c := data.BinetFormula(n)
		path = append(path, *math32.NewVector3(float32(-real(c)), float32(imag(c)), float32(-n)))
	}
	path = append(path, *math32.NewVector3(0, 0, 0))
	mat := material.NewStandard(math32.NewColor("white").Set(148.0/255, 120.0/255, 42.0/255))
	mat.SetOpacity(0.25)
	scene.Add(graphic.NewMesh(geometry.NewTube(path, 0.007, 32, true), mat))

	title := gui.NewLabel("Environments")
	title.SetFontSize(24)
	title.SetColor(math32.NewColor("white"))
	title.SetPosition(24, 20)
	scene.Add(title)
	colors := []*math32.Color{
		math32.NewColor("white").Set(0, 0.349, 0.643),
		math32.NewColor("white").Set(1, 0.224, 0),
	}
	for index, element := range data.Environments() {
		c := data.BinetFormula(-float64(index))
		position := math32.NewVector3(float32(-real(c)), float32(imag(c)), float32(index))
		mesh := graphic.NewMesh(geometry.NewSphere(0.1, 100, 100), material.NewStandard(colors[index]))
		mesh.SetLoaderID(element.Name)
		mesh.SetPositionVec(position)
		scene.Add(mesh)

		label := gui.NewLabel(element.Name)
		label.SetFontSize(20)
		label.SetColor(colors[index])
		label.SetPosition(24, float32(60+index*30))
		scene.Add(label)
	}
	help := gui.NewLabel("Drag to rotate | Scroll to zoom | Esc to close")
	help.SetPosition(24, 140)
	help.SetColor(math32.NewColor("silver"))
	scene.Add(help)

	a.Gls().ClearColor(0.06, 0.08, 0.12, 1)
	frameRater := util.NewFrameRater(30)
	a.Run(func(r *renderer.Renderer, _ time.Duration) {
		frameRater.Start()
		a.Gls().Clear(gls.DEPTH_BUFFER_BIT | gls.STENCIL_BUFFER_BIT | gls.COLOR_BUFFER_BIT)
		r.Render(scene, cam)
		frameRater.Wait()
	})
}
