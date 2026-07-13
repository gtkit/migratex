package make

import "testing"

func BenchmarkParseMigrationName(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		if _, _, _, _, err := parseMigrationName("add_pay_mch_id_to_orders_table"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkBuildAddColumnSQL(b *testing.B) {
	b.ReportAllocs()
	opts := addColumnOptions{
		columnType: "VARCHAR(64)",
		notNull:    true,
		defaultVal: "''",
		hasDefault: true,
		comment:    "支付商户号",
		after:      "pay_channel",
	}

	for b.Loop() {
		if _, err := opts.buildSQL("orders", "pay_mch_id"); err != nil {
			b.Fatal(err)
		}
	}
}
