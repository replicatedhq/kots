package snapshot

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
	"time"

	"github.com/replicatedhq/kots/pkg/snapshot/types"
	"github.com/stretchr/testify/require"
	velerov1 "github.com/vmware-tanzu/velero/pkg/apis/velero/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	testclient "k8s.io/client-go/kubernetes/fake"
	"k8s.io/utils/pointer"
	kbclient "sigs.k8s.io/controller-runtime/pkg/client"
	kbclientfake "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestOtherS3Checksums(t *testing.T) {
	for _, tc := range []struct {
		name     string
		existing map[string]string
		disable  *bool
		wantOff  bool
	}{
		{"new location uses plugin default", nil, nil, false},
		{"disable on restore", nil, pointer.Bool(true), true},
		{"preserve absent", map[string]string{}, nil, false},
		{"preserve empty on save", map[string]string{"checksumAlgorithm": ""}, nil, true},
		{"drop unsupported algorithm", map[string]string{"checksumAlgorithm": "CRC32"}, nil, false},
		{"restore plugin default", map[string]string{"checksumAlgorithm": ""}, pointer.Bool(false), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var existing *types.Store
			if tc.existing != nil {
				existing = &types.Store{Other: otherS3FromConfig(tc.existing)}
			}
			store, _, err := buildNewStore(t.Context(), nil, existing, ConfigureStoreOptions{
				Other:              &types.StoreOther{Endpoint: "https://s3.example.com", Region: "us-east-1", AccessKeyID: "test", SecretAccessKey: "test"},
				DisableS3Checksums: tc.disable,
			})
			require.NoError(t, err)
			config := otherS3Config(store.Other)
			value, present := config["checksumAlgorithm"]
			require.Equal(t, tc.wantOff, present)
			require.Empty(t, value)
			require.Equal(t, "https://s3.example.com", config["s3Url"])
		})
	}
}

func Test_updateExistingStore(t *testing.T) {
	type updateExistingStoreArgs struct {
		context       context.Context
		clientset     kubernetes.Interface
		existingStore *types.Store
		options       ConfigureStoreOptions
	}

	hostPathConfig := &types.FileSystemConfig{
		HostPath: pointer.String("/my/host/path"),
	}

	hostPathBucket, err := GetLvpBucket(hostPathConfig)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name              string
		args              updateExistingStoreArgs
		wantStore         *types.Store
		wantRestart       bool
		wantErr           bool
		wantValidationErr error
	}{
		{
			name: "update existing store to aws -- should succeed",
			args: updateExistingStoreArgs{
				context:       context.TODO(),
				clientset:     testclient.NewSimpleClientset(),
				existingStore: &types.Store{},
				options: ConfigureStoreOptions{
					Provider: "aws",
					Bucket:   "my-bucket",
					Path:     "my-path",
					AWS: &types.StoreAWS{
						Region:          "us-east-1",
						UseInstanceRole: false,
						AccessKeyID:     "access-key",
						SecretAccessKey: "secret-key",
					},
				},
			},
			wantStore: &types.Store{
				Provider: "aws",
				Bucket:   "my-bucket",
				Path:     "my-path",
				AWS: &types.StoreAWS{
					Region:          "us-east-1",
					UseInstanceRole: false,
					AccessKeyID:     "access-key",
					SecretAccessKey: "secret-key",
				},
			},
			wantRestart: true,
			wantErr:     false,
		},
		{
			name: "update existing store to aws -- using instance role, so credentials are not required and will be set to empty strings",
			args: updateExistingStoreArgs{
				context:       context.TODO(),
				clientset:     testclient.NewSimpleClientset(),
				existingStore: &types.Store{},
				options: ConfigureStoreOptions{
					Provider: "aws",
					Bucket:   "my-bucket",
					Path:     "my-path",
					AWS: &types.StoreAWS{
						Region:          "us-east-1",
						UseInstanceRole: true,
					},
				},
			},
			wantStore: &types.Store{
				Provider: "aws",
				Bucket:   "my-bucket",
				Path:     "my-path",
				AWS: &types.StoreAWS{
					Region:          "us-east-1",
					UseInstanceRole: true,
					AccessKeyID:     "",
					SecretAccessKey: "",
				},
			},
			wantRestart: true,
			wantErr:     false,
		},
		{
			name: "update existing store to aws -- no credentials and not using instance role, should fail with validation error",
			args: updateExistingStoreArgs{
				context:       context.TODO(),
				clientset:     testclient.NewSimpleClientset(),
				existingStore: &types.Store{},
				options: ConfigureStoreOptions{
					Provider: "aws",
					Bucket:   "my-bucket",
					Path:     "my-path",
					AWS: &types.StoreAWS{
						Region:          "us-east-1",
						UseInstanceRole: false,
					},
				},
			},
			wantStore:         nil,
			wantRestart:       false,
			wantErr:           true,
			wantValidationErr: &InvalidStoreDataError{Message: "missing access key id and/or secret access key and/or region"},
		},
		{
			name: "update existing store to aws -- redacted secret key, should fail with validation error",
			args: updateExistingStoreArgs{
				context:       context.TODO(),
				clientset:     testclient.NewSimpleClientset(),
				existingStore: &types.Store{},
				options: ConfigureStoreOptions{
					Provider: "aws",
					Bucket:   "my-bucket",
					Path:     "my-path",
					AWS: &types.StoreAWS{
						Region:          "us-east-1",
						UseInstanceRole: false,
						AccessKeyID:     "access-key",
						SecretAccessKey: "****REDACTED****",
					},
				},
			},
			wantStore:         nil,
			wantRestart:       false,
			wantErr:           true,
			wantValidationErr: &InvalidStoreDataError{Message: "invalid aws secret access key"},
		},
		{
			name: "update existing store to google -- use json file, should succeed",
			args: updateExistingStoreArgs{
				context:       context.TODO(),
				clientset:     testclient.NewSimpleClientset(),
				existingStore: &types.Store{},
				options: ConfigureStoreOptions{
					Provider: "gcp",
					Bucket:   "my-bucket",
					Path:     "my-path",
					Google: &types.StoreGoogle{
						JSONFile: "my-json-file",
					},
				},
			},
			wantStore: &types.Store{
				Provider: "gcp",
				Bucket:   "my-bucket",
				Path:     "my-path",
				Google: &types.StoreGoogle{
					JSONFile: "my-json-file",
				},
			},
			wantRestart: true,
			wantErr:     false,
		},
		{
			name: "update existing store to google -- use instance role and service account, should succeed",
			args: updateExistingStoreArgs{
				context:       context.TODO(),
				clientset:     testclient.NewSimpleClientset(),
				existingStore: &types.Store{},
				options: ConfigureStoreOptions{
					Provider: "gcp",
					Bucket:   "my-bucket",
					Path:     "my-path",
					Google: &types.StoreGoogle{
						UseInstanceRole: true,
						ServiceAccount:  "my-service-account",
					},
				},
			},
			wantStore: &types.Store{
				Provider: "gcp",
				Bucket:   "my-bucket",
				Path:     "my-path",
				Google: &types.StoreGoogle{
					UseInstanceRole: true,
					ServiceAccount:  "my-service-account",
				},
			},
			wantRestart: true,
			wantErr:     false,
		},
		{
			name: "update existing store to google -- no json file, should fail with validation error",
			args: updateExistingStoreArgs{
				context:       context.TODO(),
				clientset:     testclient.NewSimpleClientset(),
				existingStore: &types.Store{},
				options: ConfigureStoreOptions{
					Provider: "gcp",
					Bucket:   "my-bucket",
					Path:     "my-path",
					Google:   &types.StoreGoogle{},
				},
			},
			wantStore:         nil,
			wantRestart:       false,
			wantErr:           true,
			wantValidationErr: &InvalidStoreDataError{Message: "missing JSON file"},
		},
		{
			name: "update existing store to google -- instance role without service account, should fail with validation error",
			args: updateExistingStoreArgs{
				context:       context.TODO(),
				clientset:     testclient.NewSimpleClientset(),
				existingStore: &types.Store{},
				options: ConfigureStoreOptions{
					Provider: "gcp",
					Bucket:   "my-bucket",
					Path:     "my-path",
					Google: &types.StoreGoogle{
						UseInstanceRole: true,
					},
				},
			},
			wantStore:         nil,
			wantRestart:       false,
			wantErr:           true,
			wantValidationErr: &InvalidStoreDataError{Message: "missing service account"},
		},
		{
			name: "update existing store to google -- redacted json file, should fail with validation error",
			args: updateExistingStoreArgs{
				context:       context.TODO(),
				clientset:     testclient.NewSimpleClientset(),
				existingStore: &types.Store{},
				options: ConfigureStoreOptions{
					Provider: "gcp",
					Bucket:   "my-bucket",
					Path:     "my-path",
					Google: &types.StoreGoogle{
						JSONFile: "****REDACTED****",
					},
				},
			},
			wantStore:         nil,
			wantRestart:       false,
			wantErr:           true,
			wantValidationErr: &InvalidStoreDataError{Message: "invalid JSON file"},
		},
		{
			name: "update existing store to azure -- should succeed",
			args: updateExistingStoreArgs{
				context:       context.TODO(),
				clientset:     testclient.NewSimpleClientset(),
				existingStore: &types.Store{},
				options: ConfigureStoreOptions{
					Provider: "azure",
					Bucket:   "my-bucket",
					Path:     "my-path",
					Azure: &types.StoreAzure{
						ResourceGroup:  "my-resource-group",
						StorageAccount: "my-storage-account",
						SubscriptionID: "my-subscription-id",
						TenantID:       "my-tenant-id",
						ClientID:       "my-client-id",
						ClientSecret:   "my-client-secret",
						CloudName:      "my-cloud-name",
					},
				},
			},
			wantStore: &types.Store{
				Provider: "azure",
				Bucket:   "my-bucket",
				Path:     "my-path",
				Azure: &types.StoreAzure{
					ResourceGroup:  "my-resource-group",
					StorageAccount: "my-storage-account",
					SubscriptionID: "my-subscription-id",
					TenantID:       "my-tenant-id",
					ClientID:       "my-client-id",
					ClientSecret:   "my-client-secret",
					CloudName:      "my-cloud-name",
				},
			},
			wantRestart: true,
			wantErr:     false,
		},
		{
			name: "update existing store to azure -- client secret redacted, should fail with validation error",
			args: updateExistingStoreArgs{
				context:       context.TODO(),
				clientset:     testclient.NewSimpleClientset(),
				existingStore: &types.Store{},
				options: ConfigureStoreOptions{
					Provider: "azure",
					Bucket:   "my-bucket",
					Path:     "my-path",
					Azure: &types.StoreAzure{
						ResourceGroup:  "my-resource-group",
						StorageAccount: "my-storage-account",
						SubscriptionID: "my-subscription-id",
						TenantID:       "my-tenant-id",
						ClientID:       "my-client-id",
						ClientSecret:   "****REDACTED****",
						CloudName:      "my-cloud-name",
					},
				},
			},
			wantStore:         nil,
			wantRestart:       false,
			wantErr:           true,
			wantValidationErr: &InvalidStoreDataError{Message: "invalid client secret"},
		},
		{
			name: "update existing filesystem store with lvp -- the bucket changes, so we should not restart velero since the plugin will handle it",
			args: updateExistingStoreArgs{
				context:   context.TODO(),
				clientset: testclient.NewSimpleClientset(),
				existingStore: &types.Store{
					Bucket: "old-bucket",
				},
				options: ConfigureStoreOptions{
					FileSystem:      hostPathConfig,
					IsMinioDisabled: true,
				},
			},
			wantStore: &types.Store{
				Bucket:   hostPathBucket,
				Provider: SnapshotStoreHostPathProvider,
				FileSystem: &types.StoreFileSystem{
					Config: hostPathConfig,
				},
			},
			wantRestart: false,
			wantErr:     false,
		},
		{
			name: "update existing filesystem store with lvp -- the bucket is the same, so we should restart velero",
			args: updateExistingStoreArgs{
				context:   context.TODO(),
				clientset: testclient.NewSimpleClientset(),
				existingStore: &types.Store{
					Bucket: hostPathBucket,
				},
				options: ConfigureStoreOptions{
					FileSystem:      hostPathConfig,
					IsMinioDisabled: true,
				},
			},
			wantStore: &types.Store{
				Bucket:   hostPathBucket,
				Provider: SnapshotStoreHostPathProvider,
				FileSystem: &types.StoreFileSystem{
					Config: hostPathConfig,
				},
			},
			wantRestart: true,
			wantErr:     false,
		},
		{
			name: "update existing filesystem store with lvp -- it's a minio migrated store, so it should add the /velero path",
			args: updateExistingStoreArgs{
				context: context.TODO(),
				clientset: testclient.NewSimpleClientset(&corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name:      SnapshotMigrationArtifactName,
						Namespace: "default",
					},
				}),
				existingStore: &types.Store{
					Bucket: "old-bucket",
				},
				options: ConfigureStoreOptions{
					FileSystem:       hostPathConfig,
					IsMinioDisabled:  true,
					KotsadmNamespace: "default",
				},
			},
			wantStore: &types.Store{
				Bucket:   hostPathBucket,
				Provider: SnapshotStoreHostPathProvider,
				Path:     "/velero",
				FileSystem: &types.StoreFileSystem{
					Config: hostPathConfig,
				},
			},
			wantRestart: false,
			wantErr:     false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := require.New(t)

			newStore, needsVeleroRestart, err := buildNewStore(test.args.context, test.args.clientset, test.args.existingStore, test.args.options)
			if test.wantErr {
				req.Error(err)
				if test.wantValidationErr != nil {
					req.Equal(test.wantValidationErr, err)
				}
			} else {
				req.NoError(err)
			}
			req.Equal(test.wantStore, newStore)
			req.Equal(test.wantRestart, needsVeleroRestart)
		})
	}
}

func Test_validateInternalStore(t *testing.T) {
	req := require.New(t)

	namespace := "default"

	tests := []struct {
		Name         string
		Store        types.Store
		Options      ValidateStoreOptions
		ExpectErrMsg string
	}{
		{
			Name: "valid internal store using pvc",
			Store: types.Store{
				Provider: SnapshotStorePVCProvider,
				Bucket:   SnapshotStorePVCBucket,
				Path:     "",
				Internal: &types.StoreInternal{},
			},
			Options:      ValidateStoreOptions{KotsadmNamespace: namespace},
			ExpectErrMsg: "",
		},
		{
			Name: "invalid internal store using s3",
			Store: types.Store{
				Provider: "aws",
				Bucket:   "snapshot-bucket",
				Path:     "",
				Internal: &types.StoreInternal{
					AccessKeyID:     "access-key",
					SecretAccessKey: "secret-key",
					Endpoint:        "does.not.exist",
					Region:          "us-east-1",
				},
			},
			Options:      ValidateStoreOptions{KotsadmNamespace: "default"},
			ExpectErrMsg: "bucket does not exist",
		},
	}

	for _, test := range tests {
		err := validateStore(context.TODO(), &test.Store, test.Options)
		if test.ExpectErrMsg != "" {
			req.Contains(err.Error(), test.ExpectErrMsg)
		} else {
			req.NoError(err)
		}
	}
}

func Test_isMinioMigration(t *testing.T) {
	tests := []struct {
		name        string
		namespace   string
		hasArtifact bool
	}{
		{
			name:        "has artifact",
			namespace:   "default",
			hasArtifact: true,
		},
		{
			name:        "no artifact",
			namespace:   "default",
			hasArtifact: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			req := require.New(t)

			var clientset *testclient.Clientset
			if test.hasArtifact {
				clientset = testclient.NewSimpleClientset(&corev1.ConfigMap{
					TypeMeta: metav1.TypeMeta{
						APIVersion: "v1",
						Kind:       "ConfigMap",
					},
					ObjectMeta: metav1.ObjectMeta{
						Name:      SnapshotMigrationArtifactName,
						Namespace: test.namespace,
					},
				})
			} else {
				clientset = testclient.NewSimpleClientset()
			}

			result := isMinioMigration(clientset, test.namespace)
			req.Equal(test.hasArtifact, result)
		})
	}
}

func TestFindBackupStoreLocation(t *testing.T) {
	t.Setenv("POD_NAMESPACE", "default")
	testVeleroNamespace := "velero"
	testBsl := &velerov1.BackupStorageLocation{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "default",
			Namespace: testVeleroNamespace,
		},
		Spec: velerov1.BackupStorageLocationSpec{
			Provider: "aws",
			Default:  true,
		},
	}
	veleroNamespaceConfigmap := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{
			Name: "kotsadm-velero-namespace",
		},
		Data: map[string]string{
			"veleroNamespace": testVeleroNamespace,
		},
	}
	veleroDeployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "velero",
			Namespace: testVeleroNamespace,
		},
	}

	type args struct {
		clientset        kubernetes.Interface
		ctrlclient       kbclient.Client
		kotsadmNamespace string
	}
	tests := []struct {
		name    string
		args    args
		want    *velerov1.BackupStorageLocation
		wantErr bool
	}{
		{
			name: "backup store location found",
			args: args{
				clientset:        fake.NewSimpleClientset(veleroNamespaceConfigmap, veleroDeployment),
				ctrlclient:       kbclientfake.NewFakeClient(testBsl),
				kotsadmNamespace: "default",
			},
			want: testBsl,
		},
		{
			name: "return nil if no backup store location found",
			args: args{
				clientset:        fake.NewSimpleClientset(veleroNamespaceConfigmap, veleroDeployment),
				ctrlclient:       kbclientfake.NewFakeClient(),
				kotsadmNamespace: "default",
			},
			want: nil,
		},
		{
			name: "return nil if no velero deployment found",
			args: args{
				clientset:        fake.NewSimpleClientset(veleroNamespaceConfigmap),
				ctrlclient:       kbclientfake.NewFakeClient(testBsl),
				kotsadmNamespace: "default",
			},
			want: nil,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			got, err := FindBackupStoreLocation(ctx, tt.args.clientset, tt.args.ctrlclient, tt.args.kotsadmNamespace)
			if (err != nil) != tt.wantErr {
				t.Errorf("FindBackupStoreLocation() error = %v, wantErr %v", err, tt.wantErr)
				return
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("FindBackupStoreLocation() = %v, want %v", got, tt.want)
			}
		})
	}
}

// generateSelfSignedCertPEM returns a PEM-encoded, self-signed certificate usable as CACertData in tests.
func generateSelfSignedCertPEM(t *testing.T, commonName string) []byte {
	t.Helper()

	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)

	template := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature,
		IsCA:                  true,
		BasicConstraintsValid: true,
	}

	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &priv.PublicKey, priv)
	require.NoError(t, err)

	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func Test_newCACertHTTPClient(t *testing.T) {
	req := require.New(t)

	t.Run("no ca cert data returns nil client and no error", func(t *testing.T) {
		client, err := newCACertHTTPClient(nil)
		req.NoError(err)
		req.Nil(client)
	})

	t.Run("valid ca cert data produces a client whose transport trusts the CA in addition to system roots", func(t *testing.T) {
		certPEM := generateSelfSignedCertPEM(t, "kots-test-ca")

		expectedPool, err := x509.SystemCertPool()
		req.NoError(err)
		if expectedPool == nil {
			expectedPool = x509.NewCertPool()
		}
		req.True(expectedPool.AppendCertsFromPEM(certPEM))

		client, err := newCACertHTTPClient(certPEM)
		req.NoError(err)
		req.NotNil(client)

		transport, ok := client.Transport.(*http.Transport)
		req.True(ok, "expected client.Transport to be *http.Transport")
		req.NotNil(transport.TLSClientConfig)
		req.True(expectedPool.Equal(transport.TLSClientConfig.RootCAs), "constructed client's TLS RootCAs must include system roots plus the provided CACertData")
	})

	t.Run("valid ca cert data preserves default transport network behavior", func(t *testing.T) {
		certPEM := generateSelfSignedCertPEM(t, "kots-test-ca")

		client, err := newCACertHTTPClient(certPEM)
		req.NoError(err)
		req.NotNil(client)

		transport, ok := client.Transport.(*http.Transport)
		req.True(ok, "expected client.Transport to be *http.Transport")

		defaultTransport, ok := http.DefaultTransport.(*http.Transport)
		req.True(ok, "expected http.DefaultTransport to be *http.Transport")

		req.NotNil(transport.Proxy, "custom transport must keep proxy support (e.g. HTTPS_PROXY) from the default transport")
		req.Equal(reflect.ValueOf(defaultTransport.Proxy).Pointer(), reflect.ValueOf(transport.Proxy).Pointer(), "custom transport must reuse the default environment-based proxy function")
		req.NotNil(transport.DialContext, "custom transport must keep the default dialer (and its connect timeout) instead of hanging indefinitely")
		req.Equal(defaultTransport.TLSHandshakeTimeout, transport.TLSHandshakeTimeout)
		req.Equal(defaultTransport.IdleConnTimeout, transport.IdleConnTimeout)
		req.Equal(defaultTransport.ExpectContinueTimeout, transport.ExpectContinueTimeout)
		req.Equal(caCertHTTPClientResponseHeaderTimeout, transport.ResponseHeaderTimeout, "custom transport must bound the response-header wait so a slow or unresponsive endpoint fails validation instead of hanging indefinitely")
	})

	t.Run("invalid ca cert data returns an error", func(t *testing.T) {
		client, err := newCACertHTTPClient([]byte("not a certificate"))
		req.Error(err)
		req.Nil(client)
	})
}

func Test_validateOther_withCACert(t *testing.T) {
	req := require.New(t)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	serverCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})

	store := &types.Store{
		Provider: "aws",
		Bucket:   "snapshot-bucket",
		Other: &types.StoreOther{
			Endpoint:        server.URL,
			Region:          "us-east-1",
			AccessKeyID:     "test",
			SecretAccessKey: "test",
		},
	}

	t.Run("uploaded CA is trusted and validation succeeds", func(t *testing.T) {
		err := validateStore(context.Background(), store, ValidateStoreOptions{CACertData: serverCertPEM})
		req.NoError(err)
	})

	t.Run("without the uploaded CA validation fails with an unknown authority error", func(t *testing.T) {
		err := validateStore(context.Background(), store, ValidateStoreOptions{})
		req.Error(err)
		req.Contains(err.Error(), "certificate signed by unknown authority")
	})

	t.Run("malformed CA data is rejected end-to-end with a wrapped configuration error", func(t *testing.T) {
		err := validateStore(context.Background(), store, ValidateStoreOptions{CACertData: []byte("not a certificate")})
		req.Error(err)
		req.Contains(err.Error(), "failed to configure ca certificate")
	})

	t.Run("a well-formed but non-matching CA is rejected with an unknown authority error", func(t *testing.T) {
		wrongCACertPEM := generateSelfSignedCertPEM(t, "kots-test-wrong-ca")
		err := validateStore(context.Background(), store, ValidateStoreOptions{CACertData: wrongCACertPEM})
		req.Error(err)
		req.Contains(err.Error(), "certificate signed by unknown authority")
	})
}

func Test_validateInternalS3_withCACert(t *testing.T) {
	req := require.New(t)

	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	serverCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})

	store := &types.Store{
		Provider: "aws",
		Bucket:   "snapshot-bucket",
		Internal: &types.StoreInternal{
			Endpoint:        server.URL,
			Region:          "us-east-1",
			AccessKeyID:     "test",
			SecretAccessKey: "test",
		},
	}

	t.Run("uploaded CA is trusted and validation succeeds", func(t *testing.T) {
		err := validateStore(context.Background(), store, ValidateStoreOptions{CACertData: serverCertPEM})
		req.NoError(err)
	})

	t.Run("without the uploaded CA validation fails with an unknown authority error", func(t *testing.T) {
		err := validateStore(context.Background(), store, ValidateStoreOptions{})
		req.Error(err)
		req.Contains(err.Error(), "certificate signed by unknown authority")
	})

	t.Run("malformed CA data is rejected end-to-end with a wrapped configuration error", func(t *testing.T) {
		err := validateStore(context.Background(), store, ValidateStoreOptions{CACertData: []byte("not a certificate")})
		req.Error(err)
		req.Contains(err.Error(), "failed to configure ca certificate")
	})

	t.Run("a well-formed but non-matching CA is rejected with an unknown authority error", func(t *testing.T) {
		wrongCACertPEM := generateSelfSignedCertPEM(t, "kots-test-wrong-ca")
		err := validateStore(context.Background(), store, ValidateStoreOptions{CACertData: wrongCACertPEM})
		req.Error(err)
		req.Contains(err.Error(), "certificate signed by unknown authority")
	})
}
