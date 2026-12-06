package releases

import (
	"encoding/xml"
	"time"
)

// SparkleNamespace is the XML namespace of Sparkle's appcast extensions.
const SparkleNamespace = "http://www.andymatuschak.org/xml-namespaces/sparkle"

// MinimumMacOSVersion is sparkle:minimumSystemVersion for every item.
const MinimumMacOSVersion = "13.0"

// Sparkle matches elements by their prefixed name ("sparkle:version"), so the
// prefix is written literally and declared once on <rss>.
type rssFeed struct {
	XMLName   xml.Name   `xml:"rss"`
	Version   string     `xml:"version,attr"`
	SparkleNS string     `xml:"xmlns:sparkle,attr"`
	Channel   rssChannel `xml:"channel"`
}

type rssChannel struct {
	Title string    `xml:"title"`
	Items []rssItem `xml:"item"`
}

type rssItem struct {
	Title                string          `xml:"title"`
	PubDate              string          `xml:"pubDate"`
	Version              string          `xml:"sparkle:version"`
	ShortVersionString   string          `xml:"sparkle:shortVersionString"`
	MinimumSystemVersion string          `xml:"sparkle:minimumSystemVersion"`
	Description          *rssDescription `xml:"description,omitempty"`
	Enclosure            rssEnclosure    `xml:"enclosure"`
}

type rssDescription struct {
	Format string `xml:"sparkle:format,attr"`
	Text   string `xml:",chardata"`
}

type rssEnclosure struct {
	URL         string `xml:"url,attr"`
	Length      int64  `xml:"length,attr"`
	Type        string `xml:"type,attr"`
	EdSignature string `xml:"sparkle:edSignature,attr"`
}

type appcastItem struct {
	rel *Release
	art *Artifact
	url string
}

// renderAppcast returns a Sparkle appcast with at most one item.
func renderAppcast(channel string, item *appcastItem) ([]byte, error) {
	feed := rssFeed{
		Version:   "2.0",
		SparkleNS: SparkleNamespace,
		Channel:   rssChannel{Title: "Yapper (" + channel + ")"},
	}
	if item != nil {
		it := rssItem{
			Title:                item.rel.Version,
			PubDate:              item.rel.PublishedAt.UTC().Format(time.RFC1123Z),
			Version:              item.rel.Build,
			ShortVersionString:   item.rel.Version,
			MinimumSystemVersion: MinimumMacOSVersion,
			Enclosure: rssEnclosure{
				URL:         item.url,
				Length:      item.art.Size,
				Type:        "application/octet-stream",
				EdSignature: item.art.SparkleSignature,
			},
		}
		if item.rel.Notes != "" {
			it.Description = &rssDescription{Format: "plain-text", Text: item.rel.Notes}
		}
		feed.Channel.Items = append(feed.Channel.Items, it)
	}
	body, err := xml.MarshalIndent(feed, "", "  ")
	if err != nil {
		return nil, err
	}
	return append([]byte(xml.Header), append(body, '\n')...), nil
}
