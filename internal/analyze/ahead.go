package analyze

import (
	"runtime"
	"sync"

	"github.com/Aycan214/stablgo/internal/sources"
	"github.com/Aycan214/stablgo/internal/sqlparse"
)

// ahead parses files on all processors while the rules, which have to see them
// one after the other, work on an earlier one.
type ahead struct {
	results []chan parsedFile
	taken   int
	room    chan struct{} // limits how many parsed files wait in memory
	done    chan struct{}
	workers sync.WaitGroup
}

type parsedFile struct {
	file *sqlparse.File
	err  error
}

func parseAhead(files []sources.File) *ahead {
	workers := min(runtime.GOMAXPROCS(0), len(files))
	a := &ahead{results: make([]chan parsedFile, len(files)), room: make(chan struct{}, 8*max(workers, 1)), done: make(chan struct{})}
	for i := range a.results {
		a.results[i] = make(chan parsedFile, 1)
	}
	jobs := make(chan int)
	a.workers.Add(workers + 1)
	go func() {
		defer a.workers.Done()
		defer close(jobs)
		for i := range files {
			select {
			case a.room <- struct{}{}:
			case <-a.done:
				return
			}
			jobs <- i
		}
	}()
	for range workers {
		go func() {
			defer a.workers.Done()
			for i := range jobs {
				f, err := files[i].Parse()
				a.results[i] <- parsedFile{f, err}
			}
		}()
	}
	return a
}

// next returns the files in their order. Call it once for each.
func (a *ahead) next() (*sqlparse.File, error) {
	r := <-a.results[a.taken]
	a.taken++
	<-a.room
	return r.file, r.err
}

// stop ends the work on files that nobody will ask for.
func (a *ahead) stop() {
	close(a.done)
	a.workers.Wait()
}
