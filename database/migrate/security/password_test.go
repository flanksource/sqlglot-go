package security

import (
	"os"
	"path/filepath"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

var _ = Describe("generated passwords", func() {
	It("plans a login without a hash with a placeholder that is not SQL, and marks it", func() {
		spec := runnerSpec("app_*")
		spec.Logins[0].PasswordHash = ""
		a, err := Plan(serverPlan(spec, ServerState{}, State{Database: "master"}, databaseState("app_one")))
		Expect(err).NotTo(HaveOccurred())
		Expect(a.Statements[0]).To(Equal(Statement{
			SQL: "CREATE LOGIN [runner] WITH PASSWORD = <generated when applied>", GeneratePassword: "runner",
		}))
		Expect(a.Statements[1:]).To(HaveEach(HaveField("GeneratePassword", "")))
		Expect(Validate(a)).To(Succeed())
		Expect(a.Statements[0].withPassword("pw-X")).To(Equal("CREATE LOGIN [runner] WITH PASSWORD = N'pw-X'"))
	})

	It("plans nothing for an existing login without a hash", func() {
		spec := runnerSpec("app_*")
		spec.Logins[0].PasswordHash = ""
		server := appliedServer()
		server.Logins[0].Password = ""
		Expect(statementsOf(serverPlan(spec, server, State{Database: "master"}, appliedDatabase()))).To(BeEmpty())
	})

	It("writes each password to a private file of its own, and removes it again", func() {
		dir := filepath.Join(GinkgoT().TempDir(), "passwords")
		password, file, err := generatePassword(dir, `ACME\app/runner`)
		Expect(err).NotTo(HaveOccurred())
		other, otherFile, err := generatePassword(dir, `ACME\app/runner`)
		Expect(err).NotTo(HaveOccurred())
		Expect(other).NotTo(Equal(password))
		Expect(otherFile.Path).NotTo(Equal(file.Path))

		Expect(password).To(MatchRegexp(`^pw-[A-Z2-7]{26}$`))
		Expect(file.Login).To(Equal(`ACME\app/runner`))
		Expect(filepath.Dir(file.Path)).To(Equal(dir))
		Expect(os.ReadFile(file.Path)).To(BeEquivalentTo(password))
		for path, mode := range map[string]os.FileMode{file.Path: 0o600, dir: 0o700} {
			info, err := os.Stat(path)
			Expect(err).NotTo(HaveOccurred())
			Expect(info.Mode().Perm()).To(Equal(mode), path)
		}

		Expect(removePasswords([]PasswordFile{file, otherFile})).To(Succeed())
		Expect(os.ReadDir(dir)).To(BeEmpty())
	})
})
