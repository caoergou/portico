package gateway

import "testing"

func TestValidateUpstreamAPIKeyStructuredMultiline(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name    string
		raw     string
		wantErr bool
	}{
		{
			name: "plain bearer key",
			raw:  "sk-example-key-123456",
		},
		{
			name:    "plain bearer key with newline rejected",
			raw:     "sk-example\nkey",
			wantErr: true,
		},
		{
			name: "multiline AWS INI credentials",
			raw:  "[default]\r\naws_access_key_id = AKIAEEEEEEEEEEEEEEEE\r\naws_secret_access_key = wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY\n",
		},
		{
			name: "multiline AWS export block",
			raw:  "export AWS_ACCESS_KEY_ID=\"ASIAFFFFFFFFFFFFFFFF\"\nexport AWS_SECRET_ACCESS_KEY=\"wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY\"\nexport AWS_SESSION_TOKEN=\"tok==\"",
		},
		{
			name: "multiline AWS IAM JSON",
			raw:  "{\n\t\"access_key_id\": \"AKIAEEEEEEEEEEEEEEEE\",\n\t\"secret_access_key\": \"wJalrXUtnFEMI/K7MDENG+bPxRfiCYEXAMPLEKEY\"\n}",
		},
		{
			name: "multiline service account JSON",
			raw:  "{\n  \"type\": \"service_account\",\n  \"client_email\": \"svc@demo.iam.gserviceaccount.com\",\n  \"private_key\": \"mock-only\"\n}",
		},
		{
			name:    "AWS INI with NUL control byte rejected",
			raw:     "[default]\naws_access_key_id = AKIAEEEEEEEEEEEEEEEE\naws_secret_access_key = secret\x00",
			wantErr: true,
		},
		{
			name:    "empty rejected",
			raw:     "   \n\t  ",
			wantErr: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateUpstreamAPIKey(tc.raw)
			if tc.wantErr && err == nil {
				t.Fatalf("expected error for %s, got nil", tc.name)
			}
			if !tc.wantErr && err != nil {
				t.Fatalf("unexpected error for %s: %v", tc.name, err)
			}
		})
	}
}
