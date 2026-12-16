//! Contains the structures for parsing OPDS feeds.

use chrono::{DateTime, Utc};
use serde::{Deserialize, Deserializer, Serialize};

use crate::LinkType;

/// Holds the settings for a single instance of a server.
#[derive(Default, Debug, Clone, Serialize, Deserialize)]
#[serde(default, rename_all = "kebab-case")]
pub struct Instance {
    /// A URL string pointing to an OPDS feed.
    pub url: String,
    /// Optional username for basic authentication to the server.
    pub username: Option<String>,
    /// Optional password for basic authentication to the server.
    pub password: Option<String>,
}

/// The structure of an OPDS feed.
#[derive(Default, Debug, Clone, Serialize, Deserialize)]
pub struct Feed {
    /// List of book entries in the feed.
    #[serde(default, rename = "entry")]
    pub entries: Vec<Entry>,
    /// List of links in the feed.
    #[serde(default, rename = "link")]
    pub links: Vec<Link>,
}

/// The structure of an OPDS feed entry. Usually represents a book.
#[derive(Default, Debug, Clone, Serialize, Deserialize)]
pub struct Entry {
    /// The title of the book.
    pub title: String,
    /// The unique identifier of the book.
    pub id: String,
    /// The authors of the book.
    #[serde(default, rename = "author")]
    pub authors: Option<Vec<Author>>,
    /// The publisher of the book.
    #[serde(default, rename = "publisher")]
    pub publishers: Option<Vec<Publisher>>,
    /// The date the book was published.
    #[serde(default)]
    pub published: Option<DateTime<Utc>>,
    /// The links to the book's resources. Usually contains a link to the book files.
    #[serde(default, rename = "link")]
    pub links: Option<Vec<Link>>,
}

/// The author listed in an OPDS feed entry.
#[derive(Default, Debug, Clone, Serialize, Deserialize)]
pub struct Author {
    /// The name of the author.
    #[serde(default)]
    pub name: String,
}

/// The publisher listed in an OPDS feed entry.
/// Supports both `<publisher><name>Foo</name></publisher>` and `<dc:publisher>Foo</dc:publisher>`.
#[derive(Default, Debug, Clone, Serialize)]
pub struct Publisher {
    /// The name of the publisher.
    pub name: String,
}

impl<'de> Deserialize<'de> for Publisher {
    fn deserialize<D>(deserializer: D) -> Result<Self, D::Error>
    where
        D: Deserializer<'de>,
    {
        #[derive(Deserialize)]
        struct PublisherHelper {
            #[serde(default)]
            name: Option<String>,
            #[serde(default, rename = "$text")]
            text: Option<String>,
        }

        let helper = PublisherHelper::deserialize(deserializer)?;
        Ok(Publisher {
            name: helper.name.or(helper.text).unwrap_or_default(),
        })
    }
}

/// A link to a resource in an OPDS feed entry.
#[derive(Default, Debug, Clone, Serialize, Deserialize)]
pub struct Link {
    #[serde(rename = "@rel")]
    pub rel: Option<LinkType>,
    #[serde(rename = "@href")]
    pub href: Option<String>,
    #[serde(rename = "@type")]
    pub file_type: Option<String>,
}

#[cfg(test)]
mod tests {
    use super::*;

    /// Test parsing an OPDS entry for Frank Herbert's Dune.
    #[test]
    fn parse_entry() {
        let xml = include_str!("../tests/entry.xml");
        let entry = quick_xml::de::from_str::<Entry>(&xml);
        assert!(entry.is_ok());

        let entry = entry.unwrap();
        assert_eq!(entry.title, "Dune");
        assert_eq!(entry.id, "urn:uuid:56e99d4d-bef9-445e-8162-35aaef306006");
        assert_eq!(entry.authors.unwrap()[0].name, "Frank Herbert");
        assert_eq!(
            entry.publishers.unwrap()[0].name,
            "Penguin Publishing Group"
        );
        assert_eq!(
            entry.published.unwrap(),
            DateTime::parse_from_rfc3339("1965-08-01T00:00:00+00:00").unwrap()
        );
    }
	/// Test parsing an OPDS entry with Dublin Core `<dc:publisher>` plain text (no `<name>` element).
    #[test]
    fn parse_entry_dc_publisher() {
        let xml = r#"
        <entry xmlns="http://w3.org" xmlns:dc="http://purl.org">
            <title>Dhalgren</title>
            <id>urn:uuid:12345678-1234-1234-1234-1234567890ab</id>
            <author>
                <name>Samuel R. Delany</name>
            </author>
            <dc:publisher>William Morrow</dc:publisher>
            <dc:publisher/>
            <published>1975-01-01T00:00:00+00:00</published>
        </entry>
        "#;

        let entry = quick_xml::de::from_str::<Entry>(xml).expect("Failed to parse entry with dc:publisher");
        assert_eq!(entry.title, "Dhalgren");
        assert_eq!(entry.authors.unwrap()[0].name, "Samuel R. Delany");

        let publishers = entry.publishers.unwrap();
        assert_eq!(publishers.len(), 2);
        assert_eq!(publishers[0].name, "William Morrow");
        assert_eq!(publishers[1].name, "");
    }

    #[test]
    fn parse_bookorbit_opds_dialect() {
        let xml = r#"
        <feed xmlns="http://www.w3.org/2005/Atom"
              xmlns:dc="http://purl.org/dc/terms/">
            <title>Catalog</title>
            <id>urn:bookorbit:catalog:libraryId:1</id>
            <link rel="self" href="/api/v1/opds/catalog?page=1"/>
            <link rel="search" href="/api/v1/opds/search"/>
            <entry>
                <title>Example Book</title>
                <id>urn:bookorbit:book:1001</id>
                <author><name>Example Author</name></author>
                <dc:publisher>Example Publisher</dc:publisher>
                <link rel="http://opds-spec.org/image" href="/cover/1001" type="image/jpeg"/>
                <link rel="http://opds-spec.org/acquisition"
                      href="/api/v1/opds/1001/download?fileId=1828&amp;variant=epub"
                      type="application/epub+zip"/>
            </entry>
        </feed>
        "#;

        let feed = quick_xml::de::from_str::<Feed>(xml)
            .expect("Failed to parse BookOrbit OPDS feed");
        assert_eq!(feed.entries.len(), 1);
        assert_eq!(feed.links.len(), 2);
        assert_eq!(feed.entries[0].id, "urn:bookorbit:book:1001");
        assert_eq!(feed.entries[0].links.as_ref().unwrap().len(), 2);
        assert_eq!(
            feed.entries[0].links.as_ref().unwrap()[1].href.as_deref(),
            Some("/api/v1/opds/1001/download?fileId=1828&variant=epub")
        );
    }

}
