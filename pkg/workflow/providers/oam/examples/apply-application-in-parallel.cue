// Apply every component of the Application at once without waiting for any to be healthy, which speeds up
// installing an Application of many independent parts, such as an addon.
import "vela/oam"

apply: oam.#ApplyApplicationInParallel & {}
