package qdmobile

import "time"

func (c *Client) upkeep() {
	go c.api.KeepFresh(c.quit)
	go c.api.KeepProbing(c.quit, 60*time.Second)
	go c.api.Greet()
}
