package httpadapter

import "context"

type sourceCodeURLKey struct{}

// withSourceCodeURL places the source offer in the context every template
// renders with, so the pages outside the shell read it without carrying it as
// state.
func withSourceCodeURL(ctx context.Context, url string) context.Context {
	return context.WithValue(ctx, sourceCodeURLKey{}, url)
}

func sourceCodeURL(ctx context.Context) string {
	url, _ := ctx.Value(sourceCodeURLKey{}).(string)
	return url
}
