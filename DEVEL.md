# NitroArchive

`nitroarchive` (`nitrobutton-archive-remote`) is a streaming compressed container designed for random range reads from local files, HTTP servers, and S3-compatible object storage. A FUSE mount exposes the archive's uncompressed byte stream as a read-only file named `data`.

## Properties

- Independent, seekable Zstandard blocks; 4 MiB uncompressed by default.
- Zstandard's best-compression setting from `klauspost/compress`.
- Processor-aware parallel block compression with two Zstandard threads per worker and strictly ordered archive output.
- No temporary files during compression, decompression, remote access, or mounting.
- Complete incremental index snapshots every 250 MiB by default.
- A complete final index and fixed-size footer for efficient range lookup.
- Optional authenticated AES-256-GCM encryption of every compressed block and every index.
- Streaming recovery: decompression emits every complete block and tolerates a truncated trailing record. Authentication failures and structural corruption still produce errors.
- HTTP and S3 readers request only the compressed ranges needed for a read.

The current format represents one byte stream per archive. It is suitable for disk images, database snapshots, tar streams, and individual large files. FUSE therefore exposes one file, `data`, rather than interpreting an embedded filesystem.

## Build

Go 1.23 or newer and FUSE are required.

    go build -o nitroarchive ./cmd/nitroarchive

Alternatively, use the build script:

    ./build.sh

The script uses Docker to run `go vet` and the test suite, cross-compile every supported platform, and leave the executables in `./bin`. Override the destination with `OUTPUT_DIR` and the stamped version with `VERSION`. Tests always run before compiling: the Docker compile stages depend on the test stage, which runs `scripts/run-tests.sh` (vet, all tests, and the 100 MiB PRNG compress/decompress integrity check) and always prints a results banner. Docker can also be invoked directly:

    docker build --target test .
    docker build --target artifact --output=type=local,dest=./bin .

On Linux, install the system FUSE package if it is not already present. FUSE mounting is not supported by every container or serverless environment.

## Compression and decompression

Standard input to standard output:

    nitroarchive -c < source.img > source.nar
    nitroarchive -d < source.nar > source.img

Named files:

    nitroarchive -c -i source.img -o source.nar
    nitroarchive -d -i source.nar -o source.img

HTTP, HTTPS, and S3 URLs are also accepted as streaming inputs. S3 URLs can also be used as outputs. S3 inputs and outputs use the same credentials and endpoint configuration as FUSE mode. Outputs use multipart uploads; when the original input size is known, NitroArchive chooses a conservative part size from that size to remain safely below S3's 10,000-part limit. When the size cannot be determined, a warning is written to stderr and a 1 GiB part size is used, which supports objects up to 10 TiB. Use `-s3-part-size BYTES` to set the part size explicitly, or `-input-size BYTES` to declare the size of an input whose length is unknown, such as stdin:

    nitroarchive -c -i s3://flexvega-backup/playground/narchive.img.fat32 -o source.nar
    nitroarchive -d -i https://downloads.example.com/source.nar -o source.img
    nitroarchive -c -i source.img -o s3://archive-bucket/images/source.nar
    nitroarchive -d -i source.nar -o s3://archive-bucket/images/source.img

Configure block and checkpoint sizes in bytes:

    nitroarchive -c -block-size 8388608 -checkpoint 524288000 -i source -o source.nar

Compression remains streaming regardless of these settings. Blocks are compressed concurrently and held in a bounded pipeline until earlier blocks are ready, so archive records are always written in input order. Each compressor uses two internal Zstandard threads; the number of simultaneous block workers is derived from the processor resources available through Go's `GOMAXPROCS` setting. Memory use includes up to roughly two blocks per compression worker, the accumulated block index, and one multipart part for S3 outputs. Index snapshots are copies of the complete block table at that point, allowing a receiver or recovery tool to locate all preceding blocks before the final footer arrives.

Compression pipeline:

    Input byte stream
           |
           v
    +-------------------+
    | Split into blocks |
    +-------------------+
           |
           v
    +---------------------------------------+
    | Bounded queue                         |
    |  +----------+ +----------+     +----+ |
    |  | Worker 1 | | Worker 2 | ... | Wn | |  Zstandard compression
    |  +----------+ +----------+     +----+ |
    +---------------------------------------+
           |
           v
    +----------------------------+
    | Reorder by original block  |
    +----------------------------+
           |
           v
    [block records] -> [checkpoint indexes] -> [final index] -> [footer]
           |
           v
       .nar output

If encryption is enabled, each compressed block and index payload is encrypted and authenticated before its record is emitted.

Use `-verbose` to print progress every five seconds. Transfer totals, throughput, completion percentage, ETA, blocks and index snapshots processed, compression ratio, bytes saved, and a final strategy summary are written to stderr. ETA is shown as `unknown` when the input size is unavailable and as `0s` once a known-size input is complete. Compression reports also include block-worker count, Zstandard threads per worker, active and queued blocks, compressed and ordered-emitted block totals, and current worker utilization. In FUSE mode, verbose output reports internal getattr, open, read, cache-hit, block-load, byte, and error counters every ten seconds and when the mount stops.

## Encryption

Encryption is enabled whenever a key is supplied. The key must be exactly 32 random bytes encoded as 64 hexadecimal characters or standard base64. Generate one with:

    openssl rand -hex 32

Prefer the environment variable so the key is not exposed in process listings:

    export NITROARCHIVE_KEY='hexadecimal-key-here'
    nitroarchive -c -i source -o source.nar
    nitroarchive -d -i source.nar -o source

`-key` is also accepted. Prefixes `hex:` and `base64:` are optional. Encryption uses a random per-archive nonce prefix and a unique record sequence number. Record metadata is authenticated as AES-GCM additional data. Losing the key makes encrypted data and indexes unrecoverable.

## Default configuration

NitroArchive first loads JSON defaults and S3 credentials from `~/.nitroarchiverc`. If that file does not exist, it searches for `.nitroarchiverc` from the current working directory upward through its parent directories. Start the interactive configuration wizard with:

    nitroarchive -wizardconfig

The wizard configures block and checkpoint sizes, an optional encryption key, AWS credentials, region, S3-compatible endpoint, and path-style addressing. It can test access to an `s3://bucket/object` before saving. If the test fails, the wizard reports the error and still offers to save the configuration.

Command-line options override file defaults. `NITROARCHIVE_KEY` overrides the configured key when `-key` is not supplied. AWS and `NITROARCHIVE_S3_*` environment variables override corresponding configured S3 values. Because the file can contain secrets, it is written with user-only permissions.

Example configuration:

    {
      "block_size": 4194304,
      "checkpoint": 262144000,
      "aws_access_key_id": "...",
      "aws_secret_access_key": "...",
      "aws_region": "us-east-1",
      "s3_endpoint": "https://s3.example.com",
      "s3_path_style": true
    }

## FUSE

Mount a local archive:

    mkdir -p /mnt/nitro
    nitroarchive --fuse ./source.nar /mnt/nitro
    dd if=/mnt/nitro/data of=/dev/null skip=100 count=1

Mount an HTTP/HTTPS archive. The server must provide `Content-Length` and support byte ranges:

    nitroarchive --fuse https://downloads.example.com/source.nar /mnt/nitro

Mount S3:

    nitroarchive --fuse s3://my-bucket/images/source.nar /mnt/nitro

The mount is read-only and uses FUSE's `allow_other` setting so users other than the mounting user can access it. Non-root users may need `user_allow_other` enabled in `/etc/fuse.conf`. Unmount with the platform's normal command, such as `fusermount3 -u /mnt/nitro` or `umount /mnt/nitro`. On SIGINT or SIGTERM, NitroArchive attempts a graceful unmount and falls back to a forced/lazy unmount after five seconds.

The final index must be present for FUSE mode. Streaming decompression can recover complete blocks from an incomplete archive, but random access requires a complete final footer/index in this release.

## S3 configuration

NitroArchive uses the standard AWS SDK credential chain. Common variables include:

- `AWS_ACCESS_KEY_ID`
- `AWS_SECRET_ACCESS_KEY`
- `AWS_SESSION_TOKEN`
- `AWS_REGION`
- `AWS_PROFILE`
- `AWS_SHARED_CREDENTIALS_FILE`
- `AWS_CONFIG_FILE`
- `NITROARCHIVE_S3_ENDPOINT` for an S3-compatible endpoint
- `NITROARCHIVE_S3_PATH_STYLE=true` to force path-style bucket addressing

### AWS

    export AWS_PROFILE=archive-reader
    export AWS_REGION=eu-west-1
    nitroarchive --fuse s3://company-archives/disk.nar /mnt/nitro

S3 inputs require `s3:GetObject` for both `HeadObject` and range `GetObject` operations. S3 outputs require `s3:PutObject`.

### OVHcloud Object Storage

Use the endpoint matching the OVH region and credentials supplied by OVH:

    export AWS_ACCESS_KEY_ID='...'
    export AWS_SECRET_ACCESS_KEY='...'
    export AWS_REGION='gra'
    export NITROARCHIVE_S3_ENDPOINT='https://s3.gra.io.cloud.ovh.net'
    export NITROARCHIVE_S3_PATH_STYLE=false
    nitroarchive --fuse s3://archive-bucket/disk.nar /mnt/nitro

Change `gra` and the endpoint for the selected OVH region.

### Wasabi

    export AWS_ACCESS_KEY_ID='...'
    export AWS_SECRET_ACCESS_KEY='...'
    export AWS_REGION='us-east-1'
    export NITROARCHIVE_S3_ENDPOINT='https://s3.us-east-1.wasabisys.com'
    export NITROARCHIVE_S3_PATH_STYLE=false
    nitroarchive --fuse s3://archive-bucket/disk.nar /mnt/nitro

Use the Wasabi endpoint and region where the bucket was created.

## On-disk format

All integers are little-endian. The stream consists of:

1. A fixed 64-byte header containing magic, version, feature flags, configured sizes, encryption nonce prefix, and CRC.
2. Framed block and index records. Each 32-byte record header contains type, sequence, uncompressed offset/length, payload length, and CRC.
3. Independently compressed Zstandard block payloads.
4. Periodic complete index records.
5. A complete final index record.
6. A fixed 24-byte footer containing the final index offset and length.

When encryption is enabled, each record payload is independently encrypted with AES-256-GCM. The public framing permits transport and range discovery, while authenticated encrypted indexes prevent disclosure of the detailed block table without the key.

Because blocks are independent, changing block size trades compression ratio and request count against seek granularity. Larger blocks generally compress better; smaller blocks reduce data fetched for small random reads.
