// Attack 1: Steganalysis — Chi-Square + RS Analysis
//
// Detects LSB steganography in an image without knowing the password. Natural
// images have unequal LSB pair frequencies and a near-zero RS asymmetry;
// embedding random bits homogenises the pairs and drives the asymmetry
// negative.
//
// The statistics and the per-channel thresholds come from steg/analysis, the
// same implementation `steg detect` uses; this tool only formats them. Pass
// several images (for example a clean carrier and its stego versions under
// different embedding strategies) to get a comparison table at the end.
//
// Usage:
//
//	go run ./cmd/attack1 <image.png> [image.png ...]
package main

import (
	"fmt"
	"image"
	_ "image/png"
	"os"
	"strings"

	"github.com/pableeee/steg/steg/analysis"
)

// report is the analysis of one image.
type report struct {
	path   string
	bounds image.Rectangle
	result analysis.Result
}

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintf(os.Stderr, "usage: attack1 <image.png> [image.png ...]\n")
		os.Exit(1)
	}

	fmt.Printf("=== Attack 1: Steganalysis ===\n")

	var reports []report
	for _, path := range os.Args[1:] {
		r, err := analyse(path)
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: %v\n", path, err)
			os.Exit(1)
		}
		printReport(r)
		reports = append(reports, r)
	}

	if len(reports) > 1 {
		printComparison(reports)
	}
}

func analyse(path string) (report, error) {
	img, err := loadImage(path)
	if err != nil {
		return report{}, err
	}
	return report{path: path, bounds: img.Bounds(), result: analysis.Analyze(img)}, nil
}

func printReport(r report) {
	fmt.Printf("\nImage: %s  (%dx%d)\n", r.path, r.bounds.Dx(), r.bounds.Dy())

	fmt.Println("\n--- Chi-Square Test (high p = LSB pairs too uniform) ---")
	for _, c := range r.result.ChiSquare {
		if c.DF < 1 {
			fmt.Printf("  Channel %s: too few distinct values to test  <- N/A\n", c.Channel)
			continue
		}
		fmt.Printf("  Channel %s: χ²=%10.2f  p=%.4f%s\n", c.Channel, c.ChiSq, c.PValue, flag(c.Suspicious))
	}

	fmt.Println("\n--- RS Analysis (negative asym = embedding signature) ---")
	for _, s := range r.result.RS {
		if s.Groups == 0 {
			fmt.Printf("  Channel %s: image narrower than 4 pixels, no groups to test  <- N/A\n", s.Channel)
			continue
		}
		fmt.Printf("  Channel %s: Rm=%.4f  Rnm=%.4f  Sm=%.4f  Snm=%.4f  asym=%+.4f%s\n",
			s.Channel, s.Rm, s.Rnm, s.Sm, s.Snm, s.Asymmetry, flag(s.Suspicious))
	}

	fmt.Printf("\n--- Verdict: %s ---\n", verdictLine(r.result))
	fmt.Println("Both tests look for LSB replacement and do not see LSB matching: NO_ALERT is not evidence of a clean image.")
}

// printComparison prints one row per image: chi-square p-values and RS
// asymmetries per channel (n/a where the test could not run), and the verdict.
func printComparison(reports []report) {
	fmt.Printf("\n=== Comparison ===\n\n")
	const row = "%-32s  %-24s  %-25s  %s\n"
	fmt.Printf(row, "image", "chi-square p (R/G/B)", "RS asym (R/G/B)", "verdict")
	for _, r := range reports {
		var p, a []string
		for _, c := range r.result.ChiSquare {
			if c.DF < 1 {
				p = append(p, "n/a")
				continue
			}
			p = append(p, fmt.Sprintf("%.4f", c.PValue))
		}
		for _, s := range r.result.RS {
			if s.Groups == 0 {
				a = append(a, "n/a")
				continue
			}
			a = append(a, fmt.Sprintf("%+.4f", s.Asymmetry))
		}
		hits, applicable, total := suspiciousCount(r.result)
		fmt.Printf(row, r.path, strings.Join(p, " / "), strings.Join(a, " / "),
			fmt.Sprintf("%s (%d/%d of %d)", r.result.Verdict, hits, applicable, total))
	}
}

// verdictLine is the verdict with its counts: flags over the tests that could
// run, and how many of all tests those are.
func verdictLine(res analysis.Result) string {
	hits, applicable, total := suspiciousCount(res)
	return fmt.Sprintf("%s (%d/%d applicable tests suspicious; %d of %d tests applicable)",
		res.Verdict, hits, applicable, applicable, total)
}

// suspiciousCount returns the flagged results, the results that could be
// evaluated (analysis.Result.Applicable) and the number of results. A result
// that could not be evaluated is never flagged, so hits <= applicable.
func suspiciousCount(res analysis.Result) (hits, applicable, total int) {
	for _, c := range res.ChiSquare {
		if c.Suspicious {
			hits++
		}
	}
	for _, s := range res.RS {
		if s.Suspicious {
			hits++
		}
	}
	return hits, res.Applicable, len(res.ChiSquare) + len(res.RS)
}

func flag(suspicious bool) string {
	if suspicious {
		return "  <- SUSPICIOUS"
	}
	return ""
}

func loadImage(path string) (image.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	return img, err
}
