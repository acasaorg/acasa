package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"github.com/acasaorg/acasa/internal/storage"
)

// Disks are all disks of the server.
type Disks struct {
	Disks []Disk `json:"disks"`
}

// Disk says what one disk of the server is used for.
type Disk struct {
	Name       string         `json:"name" doc:"What the system calls it now, such as sda. It can change with every restart, so never use it to remember a disk"`
	Model      string         `json:"model,omitempty"`
	Serial     string         `json:"serial,omitempty"`
	SizeBytes  int64          `json:"size_bytes" doc:"0 when the disk doesn't say it"`
	Connection string         `json:"connection,omitempty" doc:"Such as sata, usb or nvme. Show unknown values as given"`
	ReadOnly   bool           `json:"read_only"`
	Use        string         `json:"use" doc:"system: the server runs from it. pool: it belongs to something that another system manages, named in pool. in_use: it is mounted or used in another way, or unclear. data: it holds files, and nothing seems to use them. nothing_found: nothing was recognised on it, which doesn't prove that it is empty. Treat unknown values as in_use"`
	Unclear    bool           `json:"unclear" doc:"True when the disk counts as in use only because the server can't tell"`
	Pool       string         `json:"pool,omitempty" doc:"Only for the use pool: zfs, mdadm, lvm, luks, bcache, ceph or btrfs. Show unknown values as given"`
	Contents   []DiskContents `json:"contents" doc:"What was recognised on the disk and its partitions"`
}

// DiskContents is one thing that was recognised on a disk.
type DiskContents struct {
	Type  string `json:"type" doc:"As the system calls it, such as ext4 or zfs_member"`
	Label string `json:"label,omitempty" doc:"The name that somebody gave it"`
}

func toDisk(d storage.Disk) Disk {
	out := Disk{
		Name: d.Name, Model: d.Model, Serial: d.Serial, SizeBytes: d.Size, Connection: d.Connection, ReadOnly: d.ReadOnly,
		Use: string(d.Use), Unclear: d.Unclear, Pool: d.Pool, Contents: make([]DiskContents, len(d.Contents)),
	}
	for i, c := range d.Contents {
		out.Contents[i] = DiskContents{Type: c.Type, Label: c.Label}
	}
	return out
}

func addDisks(r *routes) {
	list := r.Disks
	if list == nil {
		list = storage.List
	}
	add(r, admins, huma.Operation{
		OperationID: "list-disks", Method: http.MethodGet, Path: "/api/v1/disks",
		Summary:     "See the disks of the server, and what each is used for",
		Description: "It only looks. No answer here means that a disk may be erased.",
	}, func(ctx context.Context, _ *struct{}) (*struct{ Body Disks }, error) {
		disks, err := list(ctx)
		out := Disks{Disks: make([]Disk, len(disks))}
		for i, d := range disks {
			out.Disks[i] = toDisk(d)
		}
		return &struct{ Body Disks }{out}, err
	})
}
