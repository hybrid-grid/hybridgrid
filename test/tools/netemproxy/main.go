// Command netemproxy is a userspace stand-in for `tc netem delay`: a TCP
// proxy that holds every chunk of data for a fixed one-way delay in each
// direction, so a round trip through it takes 2 x delay longer. It needs no
// root and runs on macOS, where netem does not exist.
//
// Each route forwards one listen address to one target with its own delay;
// a worker started with --advertise-address set to the route's listen
// address is then reached (by the coordinator and by clients) only through
// the delay. Delays change at runtime over the control endpoint:
//
//	netemproxy -route far,127.0.0.1:60064,127.0.0.1:50064,25 -control 127.0.0.1:7070
//	curl '127.0.0.1:7070/delay?route=far&ms=0'
//
// Order is preserved and there is no bandwidth limit: this models
// propagation delay only.
package main

import (
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type route struct {
	name, listen, target string
	delayUs              atomic.Int64 // one-way delay, microseconds
}

type routeFlags []*route

func (r *routeFlags) String() string { return fmt.Sprint(len(*r), " routes") }

func (r *routeFlags) Set(v string) error {
	p := strings.Split(v, ",")
	if len(p) != 4 {
		return fmt.Errorf("route %q: want name,listen,target,delay_ms", v)
	}
	ms, err := strconv.ParseFloat(p[3], 64)
	if err != nil || ms < 0 {
		return fmt.Errorf("route %q: bad delay", v)
	}
	rt := &route{name: p[0], listen: p[1], target: p[2]}
	rt.delayUs.Store(int64(ms * 1000))
	*r = append(*r, rt)
	return nil
}

func main() {
	var routes routeFlags
	flag.Var(&routes, "route", "name,listen,target,one_way_delay_ms (repeatable)")
	control := flag.String("control", "", "HTTP address for GET /delay?route=NAME&ms=N (empty: none)")
	flag.Parse()
	if len(routes) == 0 {
		log.Fatal("at least one -route is required")
	}
	byName := map[string]*route{}
	for _, rt := range routes {
		byName[rt.name] = rt
		lis, err := net.Listen("tcp", rt.listen)
		if err != nil {
			log.Fatalf("%s: %v", rt.name, err)
		}
		log.Printf("route %s: %s -> %s, one-way delay %.3f ms", rt.name, rt.listen, rt.target, float64(rt.delayUs.Load())/1000)
		go serve(lis, rt)
	}
	if *control == "" {
		select {}
	}
	http.HandleFunc("/delay", func(w http.ResponseWriter, r *http.Request) {
		rt := byName[r.URL.Query().Get("route")]
		if rt == nil {
			http.Error(w, "unknown route", http.StatusNotFound)
			return
		}
		if v := r.URL.Query().Get("ms"); v != "" {
			ms, err := strconv.ParseFloat(v, 64)
			if err != nil || ms < 0 {
				http.Error(w, "bad ms", http.StatusBadRequest)
				return
			}
			rt.delayUs.Store(int64(ms * 1000))
			log.Printf("route %s: one-way delay now %.3f ms", rt.name, ms)
		}
		fmt.Fprintf(w, "%s %.3f\n", rt.name, float64(rt.delayUs.Load())/1000)
	})
	srv := &http.Server{Addr: *control, ReadHeaderTimeout: 5 * time.Second}
	log.Fatal(srv.ListenAndServe())
}

func serve(lis net.Listener, rt *route) {
	for {
		c, err := lis.Accept()
		if err != nil {
			log.Printf("%s: accept: %v", rt.name, err)
			return
		}
		go func() {
			up, err := net.Dial("tcp", rt.target)
			if err != nil {
				log.Printf("%s: dial %s: %v", rt.name, rt.target, err)
				c.Close()
				return
			}
			var wg sync.WaitGroup
			wg.Add(2)
			go func() { defer wg.Done(); pump(up, c, rt) }()
			go func() { defer wg.Done(); pump(c, up, rt) }()
			wg.Wait()
			c.Close()
			up.Close()
		}()
	}
}

// waitUntil returns at t. Timers on some systems (macOS) fire up to a
// millisecond or more late, which would add to every delay; sleeping until
// shortly before t and spinning the rest keeps the error in microseconds.
func waitUntil(t time.Time) {
	if d := time.Until(t) - 2*time.Millisecond; d > 0 {
		time.Sleep(d)
	}
	for time.Now().Before(t) {
		runtime.Gosched()
	}
}

type chunk struct {
	data []byte
	due  time.Time
}

// pump copies src to dst, releasing each chunk one delay after it was
// read. Reading never waits for the delay, so a burst is delayed as a
// whole, as on a long link, not serialized chunk by chunk.
func pump(dst, src net.Conn, rt *route) {
	q := make(chan chunk, 4096)
	go func() {
		defer close(q)
		buf := make([]byte, 64<<10)
		for {
			n, err := src.Read(buf)
			if n > 0 {
				d := time.Duration(rt.delayUs.Load()) * time.Microsecond
				q <- chunk{append([]byte(nil), buf[:n]...), time.Now().Add(d)}
			}
			if err != nil {
				return
			}
		}
	}()
	for c := range q {
		waitUntil(c.due)
		if _, err := dst.Write(c.data); err != nil {
			_ = src.Close() // unblocks the reader
			for range q {
			}
			return
		}
	}
	if tc, ok := dst.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	} else {
		_ = dst.Close()
	}
}
