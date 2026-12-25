package conf

// StorageConfig configures the storage service.
type StorageConfig struct {
	// Default is the default storage configuration ID; omission uses the first item.
	Default string `json:"default" mapstructure:"default"`

	// Items lists storage backend configurations; multiple platforms may be configured together.
	Items []StorageItem `json:"items" mapstructure:"items"`
}

// StorageItem configures a single storage backend.
type StorageItem struct {
	// ID uniquely identifies the configuration; uploaded files retain it to locate their original storage.
	ID string `json:"id" mapstructure:"id"`

	// Type is the storage backend type.
	Type string `json:"type" mapstructure:"type"`

	// PublicDomain is an optional public download domain; usually empty for private buckets.
	PublicDomain string `json:"public_domain" mapstructure:"public_domain"`

	// Config contains connection parameters for Type, loaded from deployment configuration.
	Config map[string]any `json:"config" mapstructure:"config"`
}

// S3Config configures AWS S3 / R2 / MinIO.
type S3Config struct {
	// UsePathStyle accesses buckets by path, for compatible services such as MinIO.
	UsePathStyle bool `json:"use_path_style" mapstructure:"use_path_style"`

	// BucketName is the object storage bucket name.
	BucketName string `json:"bucket_name" mapstructure:"bucket_name"`

	// Region is the storage service region.
	Region string `json:"region" mapstructure:"region"`

	// Endpoint is the object storage API address.
	Endpoint string `json:"endpoint" mapstructure:"endpoint"`

	// AccessKeyID is the access key identifier.
	AccessKeyID string `json:"access_key" mapstructure:"access_key"`

	// SecretKey is the secret access key value.
	SecretKey string `json:"secret_key" mapstructure:"secret_key"`

	// Session is an optional session token for temporary credentials.
	Session string `json:"session" mapstructure:"session"`

	// URLExpirationSeconds is the default download signature lifetime in seconds; zero uses 604800, which is also the maximum.
	URLExpirationSeconds int64 `json:"expiration_seconds" mapstructure:"expiration_seconds"`
}

// OSSConfig configures Alibaba Cloud OSS.
type OSSConfig struct {
	// Endpoint is the object storage API address.
	Endpoint string `json:"endpoint" mapstructure:"endpoint"`

	// AccessKeyID is the access key identifier.
	AccessKeyID string `json:"access_key" mapstructure:"access_key"`

	// AccessKeySecret is the secret access key value.
	AccessKeySecret string `json:"secret_key" mapstructure:"secret_key"`

	// BucketName is the object storage bucket name.
	BucketName string `json:"bucket_name" mapstructure:"bucket_name"`

	// Domain is the storage platform's custom download domain.
	Domain string `json:"domain" mapstructure:"domain"`

	// URLExpirationSeconds is the default download signature lifetime in seconds; zero uses 604800, which is also the maximum.
	URLExpirationSeconds int64 `json:"expiration_seconds" mapstructure:"expiration_seconds"`
}

// COSConfig configures Tencent Cloud COS.
type COSConfig struct {
	// BucketName is the object storage bucket name.
	BucketName string `json:"bucket_name" mapstructure:"bucket_name"`

	// Region is the storage service region.
	Region string `json:"region" mapstructure:"region"`

	// AppID is the Tencent Cloud application ID, combined with the bucket name to form the address.
	AppID string `json:"app_id" mapstructure:"app_id"`

	// SecretID is the Tencent Cloud credential identifier.
	SecretID string `json:"secret_id" mapstructure:"secret_id"`

	// SecretKey is the secret access key value.
	SecretKey string `json:"secret_key" mapstructure:"secret_key"`

	// Domain is the storage platform's custom download domain.
	Domain string `json:"domain" mapstructure:"domain"`

	// UseHTTPS enables HTTPS for COS; false preserves HTTP configuration semantics.
	UseHTTPS bool `json:"use_https" mapstructure:"use_https"`

	// UseAccelerate enables the COS global acceleration address.
	UseAccelerate bool `json:"use_accelerate" mapstructure:"use_accelerate"`

	// URLExpirationSeconds is the default download signature lifetime in seconds; zero uses 604800, which is also the maximum.
	URLExpirationSeconds int64 `json:"expiration_seconds" mapstructure:"expiration_seconds"`
}

// QiniuConfig configures Qiniu Cloud Kodo.
type QiniuConfig struct {
	// AccessKey is the access key identifier.
	AccessKey string `json:"access_key" mapstructure:"access_key"`

	// SecretKey is the secret access key value.
	SecretKey string `json:"secret_key" mapstructure:"secret_key"`

	// BucketName is the object storage bucket name.
	BucketName string `json:"bucket_name" mapstructure:"bucket_name"`

	// Domain is the storage platform's custom download domain.
	Domain string `json:"domain" mapstructure:"domain"`

	// Region is the storage service region.
	Region string `json:"region" mapstructure:"region"`

	// URLExpirationSeconds is the default download signature lifetime in seconds; zero uses 604800, which is also the maximum.
	URLExpirationSeconds int64 `json:"expiration_seconds" mapstructure:"expiration_seconds"`
}

// LocalConfig configures local disk storage for development or private deployments.
type LocalConfig struct {
	// BasePath is the local object storage directory.
	BasePath string `json:"base_path" mapstructure:"base_path"`
}
